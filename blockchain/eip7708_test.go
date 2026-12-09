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
	"bytes"
	"crypto/ecdsa"
	"math/big"
	"testing"

	"github.com/holiman/uint256"
	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/types/accountkey"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus/faker"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/fork"
	"github.com/kaiachain/kaia/kerrors"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/require"
)

// The EIP-7708 tests build a chain of two blocks, the last block before the Amsterdam fork
// and the fork block, and put the same transactions into both.
const eip7708ForkBlock = 2

var (
	eip7708Key, _         = crypto.HexToECDSA("8a1f9a8f95be41cd7ccb6168179afb4504aefe388d1e14474d32c45c72ce7b7a")
	eip7708FeePayerKey, _ = crypto.HexToECDSA("49a7b37aa6f6645917e7b807e9d1c00d4fa71f18343b0d4122a4d2df64dd6fee")
	eip7708Sender         = crypto.PubkeyToAddress(eip7708Key.PublicKey)
	eip7708FeePayer       = crypto.PubkeyToAddress(eip7708FeePayerKey.PublicKey)
	eip7708Rewardbase     = common.HexToAddress("0x000000000000000000000000000000000000beef")
	eip7708GasPrice       = big.NewInt(25 * params.Gkei)
)

// eip7708Log is the consensus part of a log.
type eip7708Log struct {
	address common.Address
	topics  []common.Hash
	data    []byte
}

// eip7708Transfer is the log that EIP-7708 specifies for a transfer, written out field by
// field so that the test does not depend on types.EthTransferLog.
func eip7708Transfer(from, to common.Address, amount uint64) eip7708Log {
	return eip7708Log{
		address: common.HexToAddress("0xfffffffffffffffffffffffffffffffffffffffe"),
		topics: []common.Hash{
			crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)")),
			common.BytesToHash(from.Bytes()),
			common.BytesToHash(to.Bytes()),
		},
		data: common.LeftPadBytes(new(big.Int).SetUint64(amount).Bytes(), 32),
	}
}

// eip7708Case is one transaction that is sent in both blocks.
type eip7708Case struct {
	name string
	// tx builds the transaction. nonce is the sender's nonce.
	tx func(t *testing.T, gen *BlockGen, nonce uint64) *types.Transaction
	// status is the receipt status on both sides of the fork.
	status uint
	// plain returns the logs that the contracts emit themselves; they are the same on both
	// sides of the fork. want returns all logs of the receipt in the fork block.
	// Both get the receipt's transaction and the state as it was before the block.
	plain func(c eip7708Ctx) []eip7708Log
	want  func(c eip7708Ctx) []eip7708Log
	// keeps says that the transaction leaves an account in the fork block that it does not
	// leave before the fork: the balance that SELFDESTRUCT no longer burns (EIP-8246).
	keeps bool
}

// eip7708Ctx carries what an expectation may depend on.
type eip7708Ctx struct {
	tx    *types.Transaction
	block uint64
	// nonceOf is the nonce of an account before the block.
	nonceOf func(common.Address) uint64
}

type eip7708Result struct {
	blocks   []*types.Block
	receipts []types.Receipts
	pre      []*state.StateDB // state before each block
	post     []*state.StateDB // state after each block
	chain    *BlockChain      // a second database into which the blocks were imported
}

// eip7708Run generates the two blocks with the fork at forkBlock (nil: no fork), imports them
// into a second database, which re-executes and validates them, and returns both views.
func eip7708Run(t *testing.T, forkBlock *big.Int, alloc GenesisAlloc, cases []eip7708Case) *eip7708Result {
	return eip7708RunBlocks(t, forkBlock, eip7708ForkBlock, alloc, func(_ int, gen *BlockGen) {
		for j, c := range cases {
			gen.AddTx(c.tx(t, gen, gen.TxNonce(eip7708Sender)))
			require.Len(t, gen.receipts, j+1)
		}
	})
}

// eip7708RunBlocks is eip7708Run for n blocks that fill adds the transactions to.
func eip7708RunBlocks(t *testing.T, forkBlock *big.Int, n int, alloc GenesisAlloc, fill func(i int, gen *BlockGen)) *eip7708Result {
	config := params.TestKaiaConfig("permissionless")
	config.AmsterdamCompatibleBlock = forkBlock
	require.NoError(t, fork.SetHardForkBlockNumberConfig(config))
	t.Cleanup(func() { require.NoError(t, fork.SetHardForkBlockNumberConfig(params.TestChainConfig)) })

	rich := new(big.Int).Mul(big.NewInt(params.KAIA), big.NewInt(1000))
	full := GenesisAlloc{eip7708Sender: {Balance: rich}, eip7708FeePayer: {Balance: rich}}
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
	require.Equal(t, blocks[len(blocks)-1].Hash(), chain.CurrentBlock().Hash())

	res := &eip7708Result{blocks: blocks, receipts: receipts, chain: chain}
	parent := genesis
	for _, block := range blocks {
		pre, err := state.New(parent.Root(), state.NewDatabase(db), nil, nil)
		require.NoError(t, err)
		post, err := state.New(block.Root(), state.NewDatabase(db), nil, nil)
		require.NoError(t, err)
		res.pre, res.post = append(res.pre, pre), append(res.post, post)
		parent = block
	}
	return res
}

// eip7708Check runs the cases with the fork at block 2 and without the fork, and compares
// every receipt with the expectation of its case.
func eip7708Check(t *testing.T, alloc GenesisAlloc, cases []eip7708Case) *eip7708Result {
	var (
		res      = eip7708Run(t, big.NewInt(eip7708ForkBlock), alloc, cases)
		noFork   = eip7708Run(t, nil, alloc, cases)
		system   = params.SystemAddress
		anyAfter = false
	)
	for b, block := range res.blocks {
		var (
			after    = block.NumberU64() >= eip7708ForkBlock
			logIndex uint
			stored   = res.chain.GetLogsByHash(block.Hash())
		)
		require.Len(t, res.receipts[b], len(cases))
		require.Len(t, stored, len(cases))
		for i, c := range cases {
			var (
				receipt = res.receipts[b][i]
				tx      = block.Transactions()[i]
				ctx     = eip7708Ctx{tx: tx, block: block.NumberU64(), nonceOf: res.pre[b].GetNonce}
				want    []eip7708Log
			)
			if c.plain != nil {
				want = c.plain(ctx)
			}
			if after && c.want != nil {
				want = c.want(ctx)
			}
			name := c.name + map[bool]string{false: " before the fork", true: " after the fork"}[after]

			require.Equal(t, c.status, receipt.Status, name)
			require.Len(t, receipt.Logs, len(want), name)
			require.Len(t, stored[i], len(want), name)
			for j, log := range receipt.Logs {
				require.Equal(t, want[j].address, log.Address, "%s: log %d address", name, j)
				require.Equal(t, want[j].topics, log.Topics, "%s: log %d topics", name, j)
				require.True(t, bytes.Equal(want[j].data, log.Data), "%s: log %d data: want %x have %x", name, j, want[j].data, log.Data)
				// Derived fields. The block number has to be set where the log is created.
				require.Equal(t, block.NumberU64(), log.BlockNumber, "%s: log %d block number", name, j)
				require.Equal(t, tx.Hash(), log.TxHash, name)
				require.Equal(t, uint(i), log.TxIndex, name)
				require.Equal(t, logIndex, log.Index, name)
				logIndex++

				// The same log as the importing node stored it.
				s := stored[i][j]
				require.Equal(t, log.Address, s.Address, name)
				require.Equal(t, log.Topics, s.Topics, name)
				require.True(t, bytes.Equal(log.Data, s.Data), name)
				require.Equal(t, block.NumberU64(), s.BlockNumber, "%s: stored log %d block number", name, j)
				require.Equal(t, block.Hash(), s.BlockHash, name)
				require.Equal(t, log.Index, s.Index, name)
				require.Equal(t, log.TxHash, s.TxHash, name)

				if log.Address == system {
					require.True(t, after, "%s: log from the system address before the fork", name)
					anyAfter = true
				}
			}
			// The log is in the bloom filter of the receipt exactly when it is in the receipt.
			hasTransfer := false
			for _, log := range receipt.Logs {
				hasTransfer = hasTransfer || log.Address == system
			}
			require.Equal(t, hasTransfer, types.BloomLookup(receipt.Bloom, system), name)

			// EIP-7708 charges nothing: the same transaction uses the same gas in both blocks.
			require.Equal(t, res.receipts[0][i].GasUsed, receipt.GasUsed, "%s: gas used", name)
			// Without the fork the receipt has only the contracts' own logs.
			var plain []eip7708Log
			if c.plain != nil {
				plain = c.plain(ctx)
			}
			require.Len(t, noFork.receipts[b][i].Logs, len(plain), name)
			require.Equal(t, noFork.receipts[b][i].GasUsed, receipt.GasUsed, "%s: gas used without the fork", name)
			require.Equal(t, noFork.receipts[b][i].Status, receipt.Status, name)
		}
	}
	// Nothing changes before the fork block: block 1 is the same block with and without the fork.
	require.Equal(t, noFork.blocks[0].Hash(), res.blocks[0].Hash(), "the block before the fork changed")
	require.Equal(t, noFork.blocks[0].ReceiptHash(), res.blocks[0].ReceiptHash())
	require.False(t, types.BloomLookup(res.blocks[0].Bloom(), system))
	// The fork block differs through the receipts (logs and bloom), not through the state:
	// a log does not change the state. Only the cases in which EIP-8246, active from the
	// same block, keeps a balance that was burnt before leave a different state.
	require.True(t, anyAfter, "no transfer log after the fork")
	require.NotEqual(t, noFork.blocks[1].ReceiptHash(), res.blocks[1].ReceiptHash())
	require.NotEqual(t, noFork.blocks[1].Bloom(), res.blocks[1].Bloom())
	require.True(t, types.BloomLookup(res.blocks[1].Bloom(), system))
	require.True(t, types.BloomLookup(res.blocks[1].Bloom(), params.EthTransferLogEvent))
	keeps := false
	for _, c := range cases {
		keeps = keeps || c.keeps
	}
	if keeps {
		require.NotEqual(t, noFork.blocks[1].Root(), res.blocks[1].Root(), "EIP-8246 must change the state")
	} else {
		require.Equal(t, noFork.blocks[1].Root(), res.blocks[1].Root(), "the log must not change the state")
	}
	return res
}

func eip7708Sign(t *testing.T, inner types.TxInternalData) *types.Transaction {
	signer := types.LatestSignerForChainID(params.TestChainConfig.ChainID)
	tx := types.NewTx(inner)
	if tx.IsFeeDelegatedTransaction() {
		_, err := types.SignTxAsFeePayer(tx, signer, eip7708FeePayerKey)
		require.NoError(t, err)
	}
	tx, err := types.SignTx(tx, signer, eip7708Key)
	require.NoError(t, err)
	return tx
}

// eip7708Legacy is a legacy transaction; to == nil creates a contract.
func eip7708Legacy(to *common.Address, value uint64, data []byte) func(*testing.T, *BlockGen, uint64) *types.Transaction {
	return func(t *testing.T, _ *BlockGen, nonce uint64) *types.Transaction {
		return eip7708Sign(t, &types.TxInternalDataLegacy{
			AccountNonce: nonce, Price: eip7708GasPrice, GasLimit: 500_000, Recipient: to, Amount: new(big.Int).SetUint64(value), Payload: data,
		})
	}
}

// eip7708CallCode is "LOG0, then op(gas 0xffff, target, value, no input, no output), POP, suffix".
// DELEGATECALL and STATICCALL have no value argument.
func eip7708CallCode(op vm.OpCode, target common.Address, value byte, suffix ...byte) []byte {
	code := []byte{byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.LOG0)}
	code = append(code, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0)
	if op == vm.CALL || op == vm.CALLCODE {
		code = append(code, byte(vm.PUSH1), value)
	}
	code = append(code, byte(vm.PUSH20))
	code = append(code, target.Bytes()...)
	code = append(code, byte(vm.PUSH2), 0xff, 0xff, byte(op), byte(vm.POP))
	return append(code, suffix...)
}

func eip7708SelfdestructCode(beneficiary common.Address) []byte {
	return append(append([]byte{byte(vm.PUSH20)}, beneficiary.Bytes()...), byte(vm.SELFDESTRUCT))
}

// ethTransferTestCode is the contract of go-ethereum's TestEthTransferLogs
// (core/eth_transfer_logs_test.go):
//
//	contract TestLogs {
//	  address public constant target_contract = 0x00000000000000000000000000000000DeaDBeef;
//	  address payable constant selfdestruct_addr = 0x0000000000000000000000000000000012345678;
//	  event TestEvent();
//	  event TestEvent2();
//	  function test() public payable {
//	    emit TestEvent();
//	    target_contract.call.value(msg.value/2)(abi.encodeWithSignature("test2()"));
//	  }
//	  function test2() public payable {
//	    emit TestEvent2();
//	    selfdestruct(selfdestruct_addr);
//	  }
//	}
var ethTransferTestCode = common.FromHex("6080604052600436106100345760003560e01c8063574ffc311461003957806366e41cb714610090578063f8a8fd6d1461009a575b600080fd5b34801561004557600080fd5b5061004e6100a4565b604051808273ffffffffffffffffffffffffffffffffffffffff1673ffffffffffffffffffffffffffffffffffffffff16815260200191505060405180910390f35b6100986100ac565b005b6100a26100f5565b005b63deadbeef81565b7f38e80b5c85ba49b7280ccc8f22548faa62ae30d5a008a1b168fba5f47f5d1ee560405160405180910390a1631234567873ffffffffffffffffffffffffffffffffffffffff16ff5b7f24ec1d3ff24c2f6ff210738839dbc339cd45a5294d85c79361016243157aae7b60405160405180910390a163deadbeef73ffffffffffffffffffffffffffffffffffffffff166002348161014657fe5b046040516024016040516020818303038152906040527f66e41cb7000000000000000000000000000000000000000000000000000000007bffffffffffffffffffffffffffffffffffffffffffffffffffffffff19166020820180517bffffffffffffffffffffffffffffffffffffffffffffffffffffffff83818316178352505050506040518082805190602001908083835b602083106101fd57805182526020820191506020810190506020830392506101da565b6001836020036101000a03801982511681845116808217855250505050505090500191505060006040518083038185875af1925050503d806000811461025f576040519150601f19603f3d011682016040523d82523d6000602084013e610264565b606091505b50505056fea265627a7a723158202cce817a434785d8560c200762f972d453ccd30694481be7545f9035a512826364736f6c63430005100032")

// TestEIP7708_TransferLogs covers every way the EVM moves value, on both sides of the fork.
// The first two cases are go-ethereum's TestEthTransferLogs; the others follow the cases of
// its core/eip7708_test.go and add the ones that are specific to Kaia.
func TestEIP7708_TransferLogs(t *testing.T) {
	var (
		sender = eip7708Sender
		addr   = func(s string) common.Address { return common.HexToAddress(s) }
		one    = big.NewInt(1)
		zero   = new(big.Int)

		// go-ethereum's fixture
		solCaller = addr("0xcafebabe")
		solCallee = addr("0xdeadbeef")
		solTarget = addr("0x12345678")

		eoa         = addr("0x7708000000000000000000000000000000000001")
		callee      = addr("0x7708000000000000000000000000000000000011") // STOP
		reverter    = addr("0x7708000000000000000000000000000000000012") // REVERT
		beneficiary = addr("0x7708000000000000000000000000000000000021")
		identity    = common.BytesToAddress([]byte{4}) // precompile

		caller         = addr("0x7708000000000000000000000000000000000100") // LOG0, CALL callee with 3
		callerRevert   = addr("0x7708000000000000000000000000000000000101") // LOG0, CALL reverter with 3
		callerOuter    = addr("0x7708000000000000000000000000000000000102") // LOG0, CALL callee with 3, REVERT
		callerCode     = addr("0x7708000000000000000000000000000000000103") // LOG0, CALLCODE callee with 3
		delegator      = addr("0x7708000000000000000000000000000000000104") // DELEGATECALL implementation
		implementation = addr("0x7708000000000000000000000000000000000105") // LOG0, CALL callee with 3
		callerSelf     = addr("0x7708000000000000000000000000000000000106") // CALL itself with 3
		callerPoor     = addr("0x7708000000000000000000000000000000000107") // LOG0, CALL callee with 200
		callerPrecomp  = addr("0x7708000000000000000000000000000000000108") // LOG0, CALL precompile 4 with 3
		factory        = addr("0x7708000000000000000000000000000000000109") // CREATE with 5
		factory2       = addr("0x770800000000000000000000000000000000010a") // CREATE2 with 5
		destructOther  = addr("0x770800000000000000000000000000000000010b") // SELFDESTRUCT to beneficiary
		destructSelf   = addr("0x770800000000000000000000000000000000010c") // SELFDESTRUCT to itself
		destructPre    = addr("0x770800000000000000000000000000000000010d") // SELFDESTRUCT to precompile 4
		factoryBurn    = addr("0x770800000000000000000000000000000000010e") // CREATE a child that selfdestructs, then send it 3
		delegate       = addr("0x770800000000000000000000000000000000010f") // LOG0: the code that the authority delegates to
		callerAuth     = addr("0x7708000000000000000000000000000000000110") // LOG0, CALL the authority with 3

		// EIP-7702: an externally owned account that delegates to the code of delegate.
		authKey, _ = crypto.HexToECDSA("b71c71a67e1177ad4e901695e1b4b9ee17ae16c6668d313eac2f96dbcda3f291")
		authority  = crypto.PubkeyToAddress(authKey.PublicKey)
		chainID    = params.TestChainConfig.ChainID

		stop       = []byte{byte(vm.STOP)}
		revert     = []byte{byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.REVERT)}
		testEvent  = crypto.Keccak256Hash([]byte("TestEvent()"))
		testEvent2 = crypto.Keccak256Hash([]byte("TestEvent2()"))
		log0       = func(a common.Address) eip7708Log { return eip7708Log{address: a, topics: []common.Hash{}} }
		transfer   = eip7708Transfer
		ok         = types.ReceiptStatusSuccessful
	)
	// callerSelf: if there is call data, stop; otherwise call itself with value 3 and one byte of data.
	selfCode := []byte{
		byte(vm.CALLDATASIZE), byte(vm.PUSH1), 21, byte(vm.JUMPI),
		byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 1, byte(vm.PUSH1), 0, byte(vm.PUSH1), 3,
		byte(vm.ADDRESS), byte(vm.PUSH2), 0xff, 0xff, byte(vm.CALL), byte(vm.POP), byte(vm.STOP),
		byte(vm.JUMPDEST), byte(vm.STOP),
	}
	// factory: CREATE(value 5, initcode STOP). factory2: CREATE2 with the block number as salt.
	createCode := []byte{
		byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.MSTORE8),
		byte(vm.PUSH1), 1, byte(vm.PUSH1), 0, byte(vm.PUSH1), 5, byte(vm.CREATE), byte(vm.POP), byte(vm.STOP),
	}
	create2Code := []byte{
		byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.MSTORE8),
		byte(vm.NUMBER), byte(vm.PUSH1), 1, byte(vm.PUSH1), 0, byte(vm.PUSH1), 5, byte(vm.CREATE2), byte(vm.POP), byte(vm.STOP),
	}
	// factoryBurn: CREATE(value 5, initcode "SELFDESTRUCT to beneficiary"), then CALL the
	// child, which is now marked for deletion, with value 3.
	childInit := eip7708SelfdestructCode(beneficiary) // 22 bytes
	burnCode := append([]byte{byte(vm.PUSH22)}, childInit...)
	burnCode = append(burnCode,
		byte(vm.PUSH1), 0, byte(vm.MSTORE),
		byte(vm.PUSH1), 22, byte(vm.PUSH1), 10, byte(vm.PUSH1), 5, byte(vm.CREATE),
		byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 3,
		byte(vm.DUP6), byte(vm.PUSH2), 0xff, 0xff, byte(vm.CALL), byte(vm.POP), byte(vm.POP), byte(vm.STOP),
	)
	created := func(c eip7708Ctx, creator common.Address) common.Address {
		return crypto.CreateAddress(creator, c.nonceOf(creator))
	}
	created2 := func(c eip7708Ctx) common.Address {
		return crypto.CreateAddress2(factory2, common.BigToHash(new(big.Int).SetUint64(c.block)), crypto.Keccak256(stop))
	}

	alloc := GenesisAlloc{
		// Recipients exist already, so that no transaction pays for a new account in one
		// block only and the gas of the two blocks can be compared.
		eoa: {Balance: one}, beneficiary: {Balance: one}, solTarget: {Balance: one},
		eip7708Rewardbase: {Balance: one}, params.SystemAddress: {Balance: one}, identity: {Balance: one},
		authority: {Balance: one},

		solCaller:      {Balance: zero, Code: ethTransferTestCode},
		solCallee:      {Balance: zero, Code: ethTransferTestCode},
		callee:         {Balance: zero, Code: stop},
		reverter:       {Balance: zero, Code: revert},
		caller:         {Balance: zero, Code: eip7708CallCode(vm.CALL, callee, 3, stop...)},
		callerRevert:   {Balance: zero, Code: eip7708CallCode(vm.CALL, reverter, 3, stop...)},
		callerOuter:    {Balance: zero, Code: eip7708CallCode(vm.CALL, callee, 3, revert...)},
		callerCode:     {Balance: zero, Code: eip7708CallCode(vm.CALLCODE, callee, 3, stop...)},
		delegator:      {Balance: zero, Code: eip7708CallCode(vm.DELEGATECALL, implementation, 0, stop...)[5:]}, // without the LOG0
		implementation: {Balance: zero, Code: eip7708CallCode(vm.CALL, callee, 3, stop...)},
		callerSelf:     {Balance: zero, Code: selfCode},
		callerPoor:     {Balance: zero, Code: eip7708CallCode(vm.CALL, callee, 200, stop...)},
		callerPrecomp:  {Balance: zero, Code: eip7708CallCode(vm.CALL, identity, 3, stop...)},
		factory:        {Balance: zero, Code: createCode},
		factory2:       {Balance: zero, Code: create2Code},
		destructOther:  {Balance: zero, Code: eip7708SelfdestructCode(beneficiary)},
		destructSelf:   {Balance: zero, Code: eip7708SelfdestructCode(destructSelf)},
		destructPre:    {Balance: zero, Code: eip7708SelfdestructCode(identity)},
		factoryBurn:    {Balance: zero, Code: burnCode},
		delegate:       {Balance: zero, Code: []byte{byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.LOG0), byte(vm.STOP)}},
		callerAuth:     {Balance: zero, Code: eip7708CallCode(vm.CALL, authority, 3, stop...)},
	}

	cases := []eip7708Case{
		{
			// go-ethereum TestEthTransferLogs, value 1_000_000_000: transaction, CALL and
			// SELFDESTRUCT transfers between the contracts' own logs.
			name:   "geth fixture with value",
			tx:     eip7708Legacy(&solCaller, 1_000_000_000, common.FromHex("f8a8fd6d")),
			status: ok,
			plain: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{
					{address: solCaller, topics: []common.Hash{testEvent}},
					{address: solCallee, topics: []common.Hash{testEvent2}},
				}
			},
			want: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{
					transfer(sender, solCaller, 1_000_000_000),
					{address: solCaller, topics: []common.Hash{testEvent}},
					transfer(solCaller, solCallee, 500_000_000),
					{address: solCallee, topics: []common.Hash{testEvent2}},
					transfer(solCallee, solTarget, 500_000_000),
				}
			},
		},
		{
			name:   "geth fixture without value",
			tx:     eip7708Legacy(&solCaller, 0, common.FromHex("f8a8fd6d")),
			status: ok,
			plain: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{
					{address: solCaller, topics: []common.Hash{testEvent}},
					{address: solCallee, topics: []common.Hash{testEvent2}},
				}
			},
		},
		{
			name: "transaction value to an account", tx: eip7708Legacy(&eoa, 1, nil), status: ok,
			want: func(eip7708Ctx) []eip7708Log { return []eip7708Log{transfer(sender, eoa, 1)} },
		},
		{name: "zero value", tx: eip7708Legacy(&eoa, 0, nil), status: ok},
		{name: "transfer to oneself", tx: eip7708Legacy(&sender, 1, nil), status: ok},
		{
			name: "transfer to the system address", tx: eip7708Legacy(&params.SystemAddress, 1, nil), status: ok,
			want: func(eip7708Ctx) []eip7708Log { return []eip7708Log{transfer(sender, params.SystemAddress, 1)} },
		},
		{
			// The reward base also receives the fee of every transaction; that is not logged.
			name: "transfer to the reward base", tx: eip7708Legacy(&eip7708Rewardbase, 1, nil), status: ok,
			want: func(eip7708Ctx) []eip7708Log { return []eip7708Log{transfer(sender, eip7708Rewardbase, 1)} },
		},
		{
			name: "CALL with value", tx: eip7708Legacy(&caller, 10, nil), status: ok,
			plain: func(eip7708Ctx) []eip7708Log { return []eip7708Log{log0(caller)} },
			want: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, caller, 10), log0(caller), transfer(caller, callee, 3)}
			},
		},
		{
			name: "reverted inner call", tx: eip7708Legacy(&callerRevert, 10, nil), status: ok,
			plain: func(eip7708Ctx) []eip7708Log { return []eip7708Log{log0(callerRevert)} },
			want: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, callerRevert, 10), log0(callerRevert)}
			},
		},
		{
			name: "reverted transaction", tx: eip7708Legacy(&callerOuter, 10, nil),
			status: types.ReceiptStatusErrExecutionReverted,
		},
		{
			name: "CALLCODE with value", tx: eip7708Legacy(&callerCode, 10, nil), status: ok,
			plain: func(eip7708Ctx) []eip7708Log { return []eip7708Log{log0(callerCode)} },
			want: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, callerCode, 10), log0(callerCode)}
			},
		},
		{
			// The sender of the inner transfer is the account whose balance goes down: the
			// executing context, not the account that holds the code.
			name: "CALL with value inside DELEGATECALL", tx: eip7708Legacy(&delegator, 10, nil), status: ok,
			plain: func(eip7708Ctx) []eip7708Log { return []eip7708Log{log0(delegator)} },
			want: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, delegator, 10), log0(delegator), transfer(delegator, callee, 3)}
			},
		},
		{
			name: "CALL to oneself with value", tx: eip7708Legacy(&callerSelf, 10, nil), status: ok,
			want: func(eip7708Ctx) []eip7708Log { return []eip7708Log{transfer(sender, callerSelf, 10)} },
		},
		{
			name: "CALL with more value than the balance", tx: eip7708Legacy(&callerPoor, 10, nil), status: ok,
			plain: func(eip7708Ctx) []eip7708Log { return []eip7708Log{log0(callerPoor)} },
			want: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, callerPoor, 10), log0(callerPoor)}
			},
		},
		{
			// Kaia rejects a call with value to a precompiled contract, so nothing moves
			// and there is no log. On Ethereum this transfer succeeds and is logged.
			name: "CALL with value to a precompiled contract", tx: eip7708Legacy(&callerPrecomp, 10, nil), status: ok,
			plain: func(eip7708Ctx) []eip7708Log { return []eip7708Log{log0(callerPrecomp)} },
			want: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, callerPrecomp, 10), log0(callerPrecomp)}
			},
		},
		{
			name: "CREATE with value", tx: eip7708Legacy(&factory, 10, nil), status: ok,
			want: func(c eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, factory, 10), transfer(factory, created(c, factory), 5)}
			},
		},
		{
			name: "CREATE2 with value", tx: eip7708Legacy(&factory2, 10, nil), status: ok,
			want: func(c eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, factory2, 10), transfer(factory2, created2(c), 5)}
			},
		},
		{
			name: "creation transaction with value", tx: eip7708Legacy(nil, 5, stop), status: ok,
			want: func(c eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, crypto.CreateAddress(sender, c.tx.Nonce()), 5)}
			},
		},
		{
			name: "creation transaction that reverts", tx: eip7708Legacy(nil, 5, revert),
			status: types.ReceiptStatusErrExecutionReverted,
		},
		{
			// The contract existed before the transaction (EIP-6780: only the balance moves).
			name: "SELFDESTRUCT to another account", tx: eip7708Legacy(&destructOther, 7, nil), status: ok,
			want: func(c eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, destructOther, 7), transfer(destructOther, beneficiary, 7)}
			},
		},
		{
			name: "SELFDESTRUCT to oneself", tx: eip7708Legacy(&destructSelf, 7, nil), status: ok,
			want: func(eip7708Ctx) []eip7708Log { return []eip7708Log{transfer(sender, destructSelf, 7)} },
		},
		{
			// SELFDESTRUCT credits the address without the check that CALL has.
			name: "SELFDESTRUCT to a precompiled contract", tx: eip7708Legacy(&destructPre, 7, nil), status: ok,
			want: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, destructPre, 7), transfer(destructPre, identity, 7)}
			},
		},
		{
			name:   "SELFDESTRUCT to another account in the creating transaction",
			tx:     eip7708Legacy(nil, 5, eip7708SelfdestructCode(beneficiary)),
			status: ok,
			want: func(c eip7708Ctx) []eip7708Log {
				self := crypto.CreateAddress(sender, c.tx.Nonce())
				return []eip7708Log{transfer(sender, self, 5), transfer(self, beneficiary, 5)}
			},
		},
		{
			// EIP-7702. The authorization is applied before the call, so the recipient
			// already runs the delegate's code. The recipient of the log is the account
			// that delegates, never the account that holds the code.
			name: "transaction value to an account that delegates in the same transaction",
			tx: func(t *testing.T, gen *BlockGen, nonce uint64) *types.Transaction {
				auth, err := types.SignSetCode(authKey, types.SetCodeAuthorization{
					ChainID: *uint256.MustFromBig(chainID), Address: delegate, Nonce: gen.TxNonce(authority),
				})
				require.NoError(t, err)
				return eip7708Sign(t, &types.TxInternalDataEthereumSetCode{
					ChainID: uint256.MustFromBig(chainID), AccountNonce: nonce, GasTipCap: eip7708GasPrice, GasFeeCap: eip7708GasPrice, GasLimit: 500_000,
					Recipient: authority, Amount: big.NewInt(7), AuthorizationList: []types.SetCodeAuthorization{auth},
				})
			},
			status: ok,
			plain:  func(eip7708Ctx) []eip7708Log { return []eip7708Log{log0(authority)} },
			want: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, authority, 7), log0(authority)}
			},
		},
		{
			// From here on the authority is a delegated account.
			name: "transaction value to a delegated account", tx: eip7708Legacy(&authority, 7, nil), status: ok,
			plain: func(eip7708Ctx) []eip7708Log { return []eip7708Log{log0(authority)} },
			want: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, authority, 7), log0(authority)}
			},
		},
		{
			name: "CALL with value to a delegated account", tx: eip7708Legacy(&callerAuth, 10, nil), status: ok,
			plain: func(eip7708Ctx) []eip7708Log { return []eip7708Log{log0(callerAuth), log0(authority)} },
			want: func(eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, callerAuth, 10), log0(callerAuth), transfer(callerAuth, authority, 3), log0(authority)}
			},
		},
	}
	// The two ways in which SELFDESTRUCT burnt a balance before EIP-8246. The logs are
	// the ones that EIP-7708 alone gives: with the burn gone there is nothing to add,
	// and the kept balance has not moved. What changes is the state, so these cases are
	// checked apart from the ones above, whose state must not change.
	keptCases := []eip7708Case{
		{
			// Before the fork the contract is deleted and its balance is burnt. From the
			// fork on the balance stays where it is, so there is still only one log.
			name:   "SELFDESTRUCT to oneself in the creating transaction",
			tx:     eip7708Legacy(nil, 5, []byte{byte(vm.ADDRESS), byte(vm.SELFDESTRUCT)}),
			status: ok,
			want: func(c eip7708Ctx) []eip7708Log {
				return []eip7708Log{transfer(sender, crypto.CreateAddress(sender, c.tx.Nonce()), 5)}
			},
			keeps: true,
		},
		{
			// The child is marked for self-destruction and then receives 3. Before the
			// fork the 3 are burnt when the transaction is finalized; from the fork on
			// the child keeps them. The transfer to it is logged either way.
			name: "value sent to a contract marked for self-destruction", tx: eip7708Legacy(&factoryBurn, 10, nil), status: ok,
			want: func(c eip7708Ctx) []eip7708Log {
				child := created(c, factoryBurn)
				return []eip7708Log{
					transfer(sender, factoryBurn, 10),
					transfer(factoryBurn, child, 5),
					transfer(child, beneficiary, 5),
					transfer(factoryBurn, child, 3),
				}
			},
			keeps: true,
		},
	}
	res := eip7708Check(t, alloc, cases)
	kept := eip7708Check(t, alloc, keptCases)

	// Before the fork both contracts are gone after the block and no log tells where their
	// balance went. In the fork block EIP-8246 keeps the balance: the account is still
	// there, without code and with nonce 0. Each block creates its own two contracts.
	for b, after := range []bool{false, true} {
		var (
			pre, post = kept.pre[b], kept.post[b]
			self      = crypto.CreateAddress(sender, kept.blocks[b].Transactions()[0].Nonce())
			child     = crypto.CreateAddress(factoryBurn, pre.GetNonce(factoryBurn))
		)
		require.Equal(t, after, post.Exist(self), "block %d: the contract that destroyed itself", b+1)
		require.Equal(t, after, post.Exist(child), "block %d: the child that was marked", b+1)
		if after {
			require.Equal(t, uint64(5), post.GetBalance(self).Uint64())
			require.Equal(t, uint64(3), post.GetBalance(child).Uint64())
		}
		for _, addr := range []common.Address{self, child} {
			require.Zero(t, post.GetNonce(addr))
			require.Zero(t, post.GetCodeSize(addr))
		}
	}
	// A contract that existed before the transaction keeps the balance it sends to itself.
	post := res.post[1]
	require.Equal(t, uint64(14), post.GetBalance(destructSelf).Uint64())

	// The delegated account holds the delegation designator and received the value:
	// 1 from genesis, and 7 + 7 + 3 in each of the two blocks. The delegate received nothing.
	target, delegated := types.ParseDelegation(post.GetCode(authority))
	require.True(t, delegated)
	require.Equal(t, delegate, target)
	require.Equal(t, uint64(1+2*(7+7+3)), post.GetBalance(authority).Uint64())
	require.Zero(t, post.GetBalance(delegate).Sign())
	// A Kaia value transfer cannot have such a recipient at all: the transaction is invalid.
	signer := types.LatestSignerForChainID(chainID)
	valueTransfer := eip7708Sign(t, &types.TxInternalDataValueTransfer{
		AccountNonce: post.GetNonce(sender), Price: eip7708GasPrice, GasLimit: 500_000, Recipient: authority, Amount: big.NewInt(7), From: sender,
	})
	require.ErrorIs(t, valueTransfer.Validate(post, signer, eip7708ForkBlock+1, false), kerrors.ErrToMustBeEOAWithoutCode)
}

// TestEIP7708_TxTypes sends one transaction of every type that can carry value, and of the
// types that cannot, in both blocks.
func TestEIP7708_TxTypes(t *testing.T) {
	var (
		sender    = eip7708Sender
		feePayer  = eip7708FeePayer
		gasPrice  = eip7708GasPrice
		chainID   = params.TestChainConfig.ChainID
		recipient = common.HexToAddress("0x7708000000000000000000000000000000000001")
		zeroAddr  = common.Address{}
		payable   = common.HexToAddress("0x7708000000000000000000000000000000000002") // contract: STOP
		delegate  = common.HexToAddress("0x7708000000000000000000000000000000000003")
		authKey   = func() *ecdsa.PrivateKey {
			k, _ := crypto.HexToECDSA("b71c71a67e1177ad4e901695e1b4b9ee17ae16c6668d313eac2f96dbcda3f291")
			return k
		}()
		authority = crypto.PubkeyToAddress(authKey.PublicKey)
		value     = big.NewInt(7)
		stop      = []byte{byte(vm.STOP)}
		memo      = []byte("memo")
		alloc     = GenesisAlloc{
			recipient: {Balance: big.NewInt(1)},
			payable:   {Balance: big.NewInt(1), Code: stop},
			authority: {Balance: big.NewInt(1)},
			zeroAddr:  {Balance: big.NewInt(1)},
		}
		gasLimit = uint64(500_000)
	)

	type kind struct {
		name  string
		to    *common.Address // nil: the created contract
		value bool
		inner func(nonce uint64, gen *BlockGen) types.TxInternalData
	}
	kinds := []kind{
		// Ethereum types
		{"legacy", &recipient, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataLegacy{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Recipient: &recipient, Amount: value}
		}},
		{"legacy creation", nil, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataLegacy{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Amount: value, Payload: stop}
		}},
		{"access list", &recipient, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataEthereumAccessList{ChainID: chainID, AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Recipient: &recipient, Amount: value}
		}},
		{"access list creation", nil, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataEthereumAccessList{ChainID: chainID, AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Amount: value, Payload: stop}
		}},
		{"dynamic fee", &recipient, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataEthereumDynamicFee{ChainID: chainID, AccountNonce: nonce, GasTipCap: gasPrice, GasFeeCap: gasPrice, GasLimit: gasLimit, Recipient: &recipient, Amount: value}
		}},
		{"dynamic fee creation", nil, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataEthereumDynamicFee{ChainID: chainID, AccountNonce: nonce, GasTipCap: gasPrice, GasFeeCap: gasPrice, GasLimit: gasLimit, Amount: value, Payload: stop}
		}},
		{"blob", &recipient, true, func(nonce uint64, gen *BlockGen) types.TxInternalData {
			gen.SetBlobGasUsed(params.BlobTxBlobGasPerBlob) // the only blob transaction of the block
			return &types.TxInternalDataEthereumBlob{
				ChainID: uint256.MustFromBig(chainID), AccountNonce: nonce, GasTipCap: uint256.MustFromBig(gasPrice), GasFeeCap: uint256.MustFromBig(gasPrice),
				GasLimit: gasLimit, Recipient: recipient, Amount: uint256.MustFromBig(value),
				BlobFeeCap: uint256.MustFromBig(new(big.Int).Mul(gasPrice, big.NewInt(1000))), BlobHashes: []common.Hash{common.HexToHash("0x0100000000000000000000000000000000000000000000000000000000000001")},
			}
		}},
		{"set code", &recipient, true, func(nonce uint64, gen *BlockGen) types.TxInternalData {
			auth, err := types.SignSetCode(authKey, types.SetCodeAuthorization{
				ChainID: *uint256.MustFromBig(chainID), Address: delegate, Nonce: gen.TxNonce(authority),
			})
			require.NoError(t, err)
			return &types.TxInternalDataEthereumSetCode{
				ChainID: uint256.MustFromBig(chainID), AccountNonce: nonce, GasTipCap: gasPrice, GasFeeCap: gasPrice, GasLimit: gasLimit,
				Recipient: recipient, Amount: value, AuthorizationList: []types.SetCodeAuthorization{auth},
			}
		}},

		// Kaia types with a value
		{"value transfer", &recipient, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataValueTransfer{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Recipient: recipient, Amount: value, From: sender}
		}},
		// GetTo() of this transaction is nil (see the check below), but it is executed as a
		// call to the zero address, and that is the recipient in the log.
		{"value transfer to the zero address", &zeroAddr, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataValueTransfer{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Recipient: zeroAddr, Amount: value, From: sender}
		}},
		{"fee delegated value transfer", &recipient, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedValueTransfer{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Recipient: recipient, Amount: value, From: sender, FeePayer: feePayer}
		}},
		{"fee delegated value transfer with ratio", &recipient, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedValueTransferWithRatio{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Recipient: recipient, Amount: value, From: sender, FeePayer: feePayer, FeeRatio: 30}
		}},
		{"value transfer memo", &recipient, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataValueTransferMemo{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Recipient: recipient, Amount: value, From: sender, Payload: memo}
		}},
		{"fee delegated value transfer memo", &recipient, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedValueTransferMemo{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Recipient: recipient, Amount: value, From: sender, Payload: memo, FeePayer: feePayer}
		}},
		{"fee delegated value transfer memo with ratio", &recipient, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedValueTransferMemoWithRatio{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Recipient: recipient, Amount: value, From: sender, Payload: memo, FeePayer: feePayer, FeeRatio: 30}
		}},
		{"smart contract deploy", nil, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataSmartContractDeploy{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Amount: value, From: sender, Payload: stop, CodeFormat: params.CodeFormatEVM}
		}},
		{"fee delegated smart contract deploy", nil, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedSmartContractDeploy{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Amount: value, From: sender, Payload: stop, CodeFormat: params.CodeFormatEVM, FeePayer: feePayer}
		}},
		{"fee delegated smart contract deploy with ratio", nil, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedSmartContractDeployWithRatio{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Amount: value, From: sender, Payload: stop, CodeFormat: params.CodeFormatEVM, FeePayer: feePayer, FeeRatio: 30}
		}},
		{"smart contract execution", &payable, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataSmartContractExecution{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Recipient: payable, Amount: value, From: sender}
		}},
		{"fee delegated smart contract execution", &payable, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedSmartContractExecution{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Recipient: payable, Amount: value, From: sender, FeePayer: feePayer}
		}},
		{"fee delegated smart contract execution with ratio", &payable, true, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedSmartContractExecutionWithRatio{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Recipient: payable, Amount: value, From: sender, FeePayer: feePayer, FeeRatio: 30}
		}},

		// Kaia types without a value
		{"account update", nil, false, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataAccountUpdate{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, From: sender, Key: accountkey.NewAccountKeyLegacy()}
		}},
		{"fee delegated account update", nil, false, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedAccountUpdate{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, From: sender, Key: accountkey.NewAccountKeyLegacy(), FeePayer: feePayer}
		}},
		{"fee delegated account update with ratio", nil, false, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedAccountUpdateWithRatio{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, From: sender, Key: accountkey.NewAccountKeyLegacy(), FeePayer: feePayer, FeeRatio: 30}
		}},
		{"cancel", nil, false, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataCancel{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, From: sender}
		}},
		{"fee delegated cancel", nil, false, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedCancel{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, From: sender, FeePayer: feePayer}
		}},
		{"fee delegated cancel with ratio", nil, false, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedCancelWithRatio{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, From: sender, FeePayer: feePayer, FeeRatio: 30}
		}},
		{"chain data anchoring", nil, false, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataChainDataAnchoring{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, From: sender, Payload: memo}
		}},
		{"fee delegated chain data anchoring", nil, false, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedChainDataAnchoring{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, From: sender, Payload: memo, FeePayer: feePayer}
		}},
		{"fee delegated chain data anchoring with ratio", nil, false, func(nonce uint64, _ *BlockGen) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedChainDataAnchoringWithRatio{AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, From: sender, Payload: memo, FeePayer: feePayer, FeeRatio: 30}
		}},
	}

	cases := make([]eip7708Case, 0, len(kinds))
	for _, k := range kinds {
		c := eip7708Case{
			name:   k.name,
			status: types.ReceiptStatusSuccessful,
			tx: func(t *testing.T, gen *BlockGen, nonce uint64) *types.Transaction {
				tx := eip7708Sign(t, k.inner(nonce, gen))
				if !k.value {
					require.Zero(t, tx.Value().Sign(), "%s carries a value", k.name)
				} else {
					require.Zero(t, tx.Value().Cmp(value), k.name)
				}
				// The recipient of the log is where the value went. tx.To() does not say
				// that for every type: it is nil for a creation, and also for a Kaia value
				// transfer to the zero address.
				if k.to == nil || *k.to == zeroAddr {
					require.Nil(t, tx.To(), k.name)
				} else {
					require.Equal(t, *k.to, *tx.To(), k.name)
				}
				return tx
			},
		}
		if k.value {
			c.want = func(c eip7708Ctx) []eip7708Log {
				to := crypto.CreateAddress(sender, c.tx.Nonce())
				if k.to != nil {
					to = *k.to
				}
				// The sender of the log is the sender of the transaction, never the fee payer.
				return []eip7708Log{eip7708Transfer(sender, to, value.Uint64())}
			}
		}
		cases = append(cases, c)
	}
	res := eip7708Check(t, alloc, cases)

	// One log per transaction with a value and nothing else: fees, the split between the
	// sender and the fee payer, the refund and the burn of half the fee add no log.
	valued := 0
	for _, k := range kinds {
		if k.value {
			valued++
		}
	}
	total := 0
	for _, receipt := range res.receipts[1] {
		total += len(receipt.Logs)
	}
	require.Equal(t, valued, total)
	for _, logs := range res.chain.GetLogsByHash(res.blocks[1].Hash()) {
		for _, log := range logs {
			for _, topic := range log.Topics[1:] {
				require.NotEqual(t, common.BytesToHash(feePayer.Bytes()), topic, "the fee payer appears in a transfer log")
				require.NotEqual(t, common.BytesToHash(eip7708Rewardbase.Bytes()), topic, "the reward base appears in a transfer log")
			}
		}
	}
	// The fee payer did pay in the fork block.
	require.Positive(t, res.pre[1].GetBalance(feePayer).Cmp(res.post[1].GetBalance(feePayer)))
}

// TestEIP7708_Transfer checks the conditions of the log on the function itself.
func TestEIP7708_Transfer(t *testing.T) {
	var (
		from     = common.HexToAddress("0x7708000000000000000000000000000000000040")
		to       = common.HexToAddress("0x7708000000000000000000000000000000000041")
		before   = &params.Rules{}
		after    = &params.Rules{IsAmsterdam: true}
		newState = func() *state.StateDB {
			statedb, err := state.New(types.EmptyRootHash, state.NewDatabase(database.NewMemoryDBManager()), nil, nil)
			require.NoError(t, err)
			statedb.AddBalance(from, big.NewInt(10))
			return statedb
		}
	)
	// Before the fork: no log, and the block number is not read.
	statedb := newState()
	Transfer(statedb, from, to, big.NewInt(1), nil, before)
	require.Empty(t, statedb.Logs())
	require.Equal(t, uint64(9), statedb.GetBalance(from).Uint64())
	require.Equal(t, uint64(1), statedb.GetBalance(to).Uint64())

	// After the fork: one log that carries the block number.
	statedb = newState()
	Transfer(statedb, from, to, big.NewInt(1), big.NewInt(77), after)
	logs := statedb.Logs()
	require.Len(t, logs, 1)
	want := eip7708Transfer(from, to, 1)
	require.Equal(t, want.address, logs[0].Address)
	require.Equal(t, want.topics, logs[0].Topics)
	require.Equal(t, want.data, logs[0].Data)
	require.Equal(t, uint64(77), logs[0].BlockNumber)
	require.Equal(t, uint64(9), statedb.GetBalance(from).Uint64())
	require.Equal(t, uint64(1), statedb.GetBalance(to).Uint64())

	// A reverted transfer takes its log with it.
	statedb = newState()
	snapshot := statedb.Snapshot()
	Transfer(statedb, from, to, big.NewInt(1), big.NewInt(77), after)
	statedb.RevertToSnapshot(snapshot)
	require.Empty(t, statedb.Logs())
	require.Equal(t, uint64(10), statedb.GetBalance(from).Uint64())

	// No log for a zero amount or for a transfer to oneself. The block number is not read.
	statedb = newState()
	Transfer(statedb, from, to, new(big.Int), nil, after)
	Transfer(statedb, from, from, big.NewInt(1), nil, after)
	require.Empty(t, statedb.Logs())
	require.Equal(t, uint64(10), statedb.GetBalance(from).Uint64())
}

// TestEIP7708_ComputationCost runs a contract that emits a LOG0 and sends value with CALL
// in the last block before the fork and in the fork block. The transfer logs are not
// opcodes: they add neither gas nor computation cost.
func TestEIP7708_ComputationCost(t *testing.T) {
	const forkBlock = 50
	config := params.TestKaiaConfig("permissionless")
	config.AmsterdamCompatibleBlock = big.NewInt(forkBlock)
	require.NoError(t, fork.SetHardForkBlockNumberConfig(config))
	t.Cleanup(func() { require.NoError(t, fork.SetHardForkBlockNumberConfig(params.TestChainConfig)) })

	var (
		caller = common.HexToAddress("0x7708000000000000000000000000000000000100")
		callee = common.HexToAddress("0x7708000000000000000000000000000000000011")
		code   = eip7708CallCode(vm.CALL, callee, 3, byte(vm.STOP))
		signer = types.LatestSignerForChainID(config.ChainID)
	)
	run := func(number uint64) (logs []*types.Log, gasUsed, computationCost uint64) {
		statedb, err := state.New(types.EmptyRootHash, state.NewDatabase(database.NewMemoryDBManager()), nil, nil)
		require.NoError(t, err)
		statedb.AddBalance(eip7708Sender, new(big.Int).Mul(big.NewInt(params.KAIA), big.NewInt(1000)))
		statedb.AddBalance(callee, big.NewInt(1))
		statedb.CreateSmartContractAccount(caller, params.CodeFormatEVM, config.Rules(new(big.Int).SetUint64(number)))
		require.NoError(t, statedb.SetCode(caller, code))

		tx := eip7708Legacy(&caller, 10, nil)(t, nil, 0)
		msg, err := tx.AsMessageWithAccountKeyPicker(signer, statedb, number)
		require.NoError(t, err)
		header := &types.Header{
			Number:     new(big.Int).SetUint64(number),
			Time:       big.NewInt(0),
			BlockScore: big.NewInt(0),
			Rewardbase: eip7708Rewardbase,
		}
		statedb.SetTxContext(tx.Hash(), common.Hash{}, 0)
		evm := vm.NewEVM(NewEVMBlockContext(header, nil, &eip7708Rewardbase), NewEVMTxContext(msg, header, config), statedb, config, &vm.Config{})
		res, err := NewStateTransition(evm, msg).TransitionDb()
		require.NoError(t, err)
		require.Equal(t, types.ReceiptStatusSuccessful, res.VmExecutionStatus)
		return statedb.GetLogs(tx.Hash()), res.UsedGas, evm.GetOpCodeComputationCost()
	}
	logsBefore, gasBefore, costBefore := run(forkBlock - 1)
	logsAfter, gasAfter, costAfter := run(forkBlock)

	require.Len(t, logsBefore, 1) // LOG0
	require.Len(t, logsAfter, 3)  // transaction transfer, LOG0, CALL transfer
	require.Equal(t, gasBefore, gasAfter)
	require.Equal(t, costBefore, costAfter)

	require.NotZero(t, costAfter)
	t.Logf("gas used %d, computation cost %d on both sides of the fork", gasAfter, costAfter)
}
