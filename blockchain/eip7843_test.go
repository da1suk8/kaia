// Copyright 2026 The Kaia Authors
// This file is part of the Kaia library.
//
// The Kaia library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The Kaia library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the Kaia library. If not, see <http://www.gnu.org/licenses/>.

package blockchain

import (
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus/faker"
	"github.com/kaiachain/kaia/fork"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/require"
)

type eip7843Result struct {
	blocks   []*types.Block
	receipts []types.Receipts
	post     []*state.StateDB // state after each block
	chain    *BlockChain      // a second database into which the blocks were imported
}

// eip7843Run generates n blocks with the Amsterdam fork at forkBlock (nil: no fork) and
// imports them into a second database, which re-executes and validates them.
func eip7843Run(t *testing.T, forkBlock *big.Int, n int, alloc GenesisAlloc, fill func(i int, gen *BlockGen)) *eip7843Result {
	config := params.TestKaiaConfig("permissionless")
	config.AmsterdamCompatibleBlock = forkBlock
	require.NoError(t, fork.SetHardForkBlockNumberConfig(config))
	t.Cleanup(func() { require.NoError(t, fork.SetHardForkBlockNumberConfig(params.TestChainConfig)) })

	rich := new(big.Int).Mul(big.NewInt(params.KAIA), big.NewInt(1000))
	full := GenesisAlloc{eip7708Sender: {Balance: rich}}
	for addr, account := range alloc {
		full[addr] = account
	}
	var (
		db      = database.NewMemoryDBManager()
		gspec   = &Genesis{Config: config, Alloc: full}
		genesis = gspec.MustCommit(db)
	)
	blocks, receipts := GenerateChain(config, genesis, faker.NewFaker(), db, n, func(i int, gen *BlockGen) {
		gen.SetRewardbase(eip7708Rewardbase)
		fill(i, gen)
	})
	require.Len(t, blocks, n)

	chaindb := database.NewMemoryDBManager()
	gspec.MustCommit(chaindb)
	chain, err := NewBlockChain(chaindb, nil, config, faker.NewFaker(), vm.Config{})
	require.NoError(t, err)
	t.Cleanup(chain.Stop)
	failed, err := chain.InsertChain(blocks)
	require.NoError(t, err, "import failed at block %d", failed)
	require.Equal(t, blocks[n-1].Hash(), chain.CurrentBlock().Hash())

	res := &eip7843Result{blocks: blocks, receipts: receipts, chain: chain}
	for _, block := range blocks {
		post, err := state.New(block.Root(), state.NewDatabase(db), nil, nil)
		require.NoError(t, err)
		res.post = append(res.post, post)
	}
	return res
}

// TestEIP7843_BlockContext pins what Kaia puts into the block context for SLOTNUM.
// The choice is provisional (see slotNumber): this is the test that changes with it.
func TestEIP7843_BlockContext(t *testing.T) {
	author := common.HexToAddress("0x7843000000000000000000000000000000000002")
	header := func(number, time int64) *types.Header {
		return &types.Header{Number: big.NewInt(number), Time: big.NewInt(time), BlockScore: big.NewInt(1)}
	}
	slot := func(h *types.Header) uint64 { return NewEVMBlockContext(h, nil, &author).SlotNum }

	// The block number.
	require.Equal(t, uint64(12345), slot(header(12345, 1_800_000_000)))
	// One slot per block: the next block has the next slot number, however much later
	// it is (a round change delays a block by seconds), and the time alone changes nothing.
	require.Equal(t, uint64(12346), slot(header(12346, 1_800_000_001)))
	require.Equal(t, uint64(12346), slot(header(12346, 1_800_000_030)))
	require.Equal(t, uint64(12345), slot(header(12345, 1_800_000_030)))
	// A block number above 2^32 is not truncated.
	require.Equal(t, uint64(1)<<40, slot(header(1<<40, 1_800_000_000)))
}

// TestEIP7843_Blocks executes SLOTNUM in blocks on both sides of the Amsterdam fork,
// imports the blocks into a second database, and builds the same chain without the fork.
func TestEIP7843_Blocks(t *testing.T) {
	const (
		forkBlock = 3
		n         = 5
		gasLimit  = 500_000 // of eip7708Legacy
	)
	contract := common.HexToAddress("0x7843000000000000000000000000000000000001")
	// SLOTNUM, NUMBER and TIMESTAMP into the storage slots 0, 1 and 2.
	code := []byte{
		byte(vm.SLOTNUM), byte(vm.PUSH0), byte(vm.SSTORE),
		byte(vm.NUMBER), byte(vm.PUSH1), 1, byte(vm.SSTORE),
		byte(vm.TIMESTAMP), byte(vm.PUSH1), 2, byte(vm.SSTORE),
		byte(vm.STOP),
	}
	alloc := GenesisAlloc{contract: {Nonce: 1, Code: code, Balance: new(big.Int)}}
	fill := func(i int, gen *BlockGen) {
		if i == forkBlock { // the block after the fork block is 30 seconds late
			gen.OffsetTime(30)
		}
		gen.AddTx(eip7708Legacy(&contract, 0, nil)(t, gen, gen.TxNonce(eip7708Sender)))
	}
	res := eip7843Run(t, big.NewInt(forkBlock), n, alloc, fill)
	noFork := eip7843Run(t, nil, n, alloc, fill)

	stored := func(i int, slot int64) uint64 {
		return res.post[i].GetState(contract, common.BigToHash(big.NewInt(slot))).Big().Uint64()
	}
	for i, block := range res.blocks {
		number := block.NumberU64()
		require.Equal(t, uint64(i+1), number)
		receipt := res.receipts[i][0]

		// Without the fork 0x4b is an undefined opcode in every block.
		require.Equal(t, types.ReceiptStatusErrDefault, noFork.receipts[i][0].Status, "no fork, block %d", number)
		require.Equal(t, uint64(gasLimit), noFork.receipts[i][0].GasUsed, "no fork, block %d", number)

		if number < forkBlock {
			// Nothing changes before the fork: the block is the same block.
			require.Equal(t, noFork.blocks[i].Hash(), block.Hash(), "block %d", number)
			require.Equal(t, types.ReceiptStatusErrDefault, receipt.Status, "block %d", number)
			require.Equal(t, uint64(gasLimit), receipt.GasUsed, "block %d", number)
			require.Zero(t, stored(i, 0), "block %d", number)
			require.Zero(t, stored(i, 1), "block %d", number)
			require.Zero(t, stored(i, 2), "block %d", number)
			continue
		}
		require.NotEqual(t, noFork.blocks[i].Hash(), block.Hash(), "block %d", number)
		require.Equal(t, types.ReceiptStatusSuccessful, receipt.Status, "block %d", number)
		// SLOTNUM is what the block context says, and NUMBER and TIMESTAMP are the header's.
		require.Equal(t, slotNumber(block.Header()), stored(i, 0), "block %d", number)
		require.Equal(t, number, stored(i, 1), "block %d", number)
		require.Equal(t, block.Time().Uint64(), stored(i, 2), "block %d", number)
		// The provisional choice: the block number.
		require.Equal(t, number, stored(i, 0), "block %d", number)

		// 21000 + SLOTNUM 2 + PUSH0 2 + NUMBER 2 + PUSH1 3 + TIMESTAMP 2 + PUSH1 3 + 3 SSTORE.
		// SSTORE costs 22100 for a new slot and 5000 for a slot that had another value.
		wantGas := uint64(21000 + 14 + 3*22100)
		if number > forkBlock {
			wantGas = 21000 + 14 + 3*5000
		}
		require.Equal(t, wantGas, receipt.GasUsed, "block %d", number)
	}

	// One slot per block. The generated blocks are 10 seconds apart and one of them 40.
	last := len(res.blocks) - 1
	require.Equal(t, uint64(40), res.blocks[forkBlock].Time().Uint64()-res.blocks[forkBlock-1].Time().Uint64())
	require.Equal(t, stored(forkBlock-1, 0)+1, stored(forkBlock, 0))
	require.Equal(t, stored(forkBlock, 0)+1, stored(last, 0))

	// The importing chain executed the same blocks and has the same state.
	imported, err := res.chain.StateAt(res.blocks[last].Root())
	require.NoError(t, err)
	require.Equal(t, uint64(n), imported.GetState(contract, common.Hash{}).Big().Uint64())
}
