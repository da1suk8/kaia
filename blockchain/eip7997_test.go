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

// Tests for EIP-7997: the deterministic factory contract.
//
// The EIP requires the account to be in the state. It has no change at the fork block: a
// network gets the account from its genesis or from the factory's keyless creation
// transaction. The tests cover both ways, the factory itself on both sides of the Amsterdam
// fork, and that nothing is inserted, checked or overwritten at the fork block.

package blockchain

import (
	"fmt"
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/blockchain/types/accountkey"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus/faker"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/fork"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/require"
)

// The chains of these tests have the Amsterdam fork at block 2: block 1 is the last block
// before the fork, block 2 the fork block, block 3 the block after it.
const eip7997ForkBlock = 2

var (
	// The factory's keyless creation transaction, as published in the README of
	// github.com/Arachnid/deterministic-deployment-proxy and as included in Kaia Mainnet
	// (block 110189740) and Kairos (block 99064320) with the transaction hash
	// 0xeddf9e61fb9d8f5111840daef55e5fde0041f5702856532cdbb5a02998033d26.
	// A legacy transaction without a chain id (v = 27), nonce 0, gas price 100 gwei, gas
	// limit 100000. Its signature values are made up (r = s = 0x22...22), so nobody has the
	// key of the sender that they recover to.
	eip7997KeylessTx     = common.FromHex("0xf8a58085174876e800830186a08080b853604580600e600039806000f350fe7fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffe03601600081602082378035828234f58015156039578182fd5b8082525050506014600cf31ba02222222222222222222222222222222222222222222222222222222222222222a02222222222222222222222222222222222222222222222222222222222222222")
	eip7997KeylessHash   = common.HexToHash("0xeddf9e61fb9d8f5111840daef55e5fde0041f5702856532cdbb5a02998033d26")
	eip7997KeylessSigner = common.HexToAddress("0x3fAB184622Dc19b6109349B94811493BF2a45362")
	// keccak256 of the factory's code as stored on Ethereum Mainnet, Kaia Mainnet and Kairos
	// (codeHash of kaia_getAccount, read on 2026-12-04).
	eip7997CodeHash = common.HexToHash("0x2fa86add0aed31f33a762c9d88e807c475bd51d0f52bd0955754b2608f7e4989")
	// The most the keyless transaction can cost: gas limit times gas price = 0.01 KAIA.
	eip7997KeylessCost = new(big.Int).Mul(big.NewInt(100_000), big.NewInt(100*params.Gkei))

	eip7997Key, _     = crypto.HexToECDSA("b71c71a67e1177ad4e901695e1b4b9ee17ae16c6668d313eac2f96dbcda3f291")
	eip7997Sender     = crypto.PubkeyToAddress(eip7997Key.PublicKey)
	eip7997Rewardbase = common.HexToAddress("0x000000000000000000000000000000000000beef")
	eip7997GasPrice   = big.NewInt(25 * params.Gkei)

	// Initcode that deploys the one-byte code 0xfe:
	// PUSH1 0xfe PUSH1 0 MSTORE8 PUSH1 1 PUSH1 0 RETURN
	eip7997Initcode = common.FromHex("60fe60005360016000f3")
	eip7997Runtime  = []byte{0xfe}

	// The account that the EIP specifies for a genesis: the code and nonce 1.
	eip7997GenesisFactory = GenesisAccount{Nonce: 1, Code: params.DeterministicFactoryCode, Balance: new(big.Int)}
)

// eip7997Chain is a generated chain and a second database into which it was imported.
type eip7997Chain struct {
	config   *params.ChainConfig
	blocks   []*types.Block
	receipts []types.Receipts
	chain    *BlockChain
}

// stateAt returns the state after the given block (0: the genesis) as the importing node has it.
func (c *eip7997Chain) stateAt(t *testing.T, number uint64) *state.StateDB {
	t.Helper()
	block := c.chain.GetBlockByNumber(number)
	require.NotNil(t, block, "block %d", number)
	st, err := c.chain.StateAt(block.Root())
	require.NoError(t, err)
	return st
}

// eip7997Run generates n blocks with the Amsterdam fork at forkBlock (nil: no fork) and
// imports them into a second database, which re-executes and validates them.
func eip7997Run(t *testing.T, forkBlock *big.Int, alloc GenesisAlloc, n int, fill func(i int, gen *BlockGen)) *eip7997Chain {
	t.Helper()
	config := params.TestKaiaConfig("permissionless")
	config.AmsterdamCompatibleBlock = forkBlock
	require.NoError(t, fork.SetHardForkBlockNumberConfig(config))
	t.Cleanup(func() { require.NoError(t, fork.SetHardForkBlockNumberConfig(params.TestChainConfig)) })

	full := GenesisAlloc{eip7997Sender: {Balance: new(big.Int).Mul(big.NewInt(params.KAIA), big.NewInt(1000))}}
	for addr, acc := range alloc {
		full[addr] = acc
	}
	var (
		db      = database.NewMemoryDBManager()
		gspec   = &Genesis{Config: config, Alloc: full}
		genesis = gspec.MustCommit(db)
	)
	blocks, receipts := GenerateChain(config, genesis, faker.NewFaker(), db, n, func(i int, gen *BlockGen) {
		gen.SetRewardbase(eip7997Rewardbase)
		if fill != nil {
			fill(i, gen)
		}
	})
	require.Len(t, blocks, n)

	chaindb := database.NewMemoryDBManager()
	gspec.MustCommit(chaindb)
	chain, err := NewBlockChain(chaindb, nil, config, faker.NewFaker(), vm.Config{})
	require.NoError(t, err)
	t.Cleanup(chain.Stop)
	at, err := chain.InsertChain(blocks)
	require.NoError(t, err, "import failed at block %d", at)
	require.Equal(t, blocks[n-1].Hash(), chain.CurrentBlock().Hash())

	return &eip7997Chain{config: config, blocks: blocks, receipts: receipts, chain: chain}
}

// eip7997Forks are the chains that every case runs on. The EIP changes nothing at the fork,
// so the results must be the same on all of them.
var eip7997Forks = []struct {
	name      string
	forkBlock *big.Int
}{
	{"with the fork at block 2", big.NewInt(eip7997ForkBlock)},
	{"without the fork", nil},
}

// eip7997Keyless decodes the keyless creation transaction.
func eip7997Keyless(t *testing.T) *types.Transaction {
	t.Helper()
	tx := new(types.Transaction)
	require.NoError(t, rlp.DecodeBytes(eip7997KeylessTx, tx))
	return tx
}

// eip7997Call is a legacy transaction from the funded test account to the factory.
func eip7997Call(t *testing.T, config *params.ChainConfig, nonce uint64, value int64, gas uint64, input []byte) *types.Transaction {
	t.Helper()
	tx := types.NewTransaction(nonce, params.DeterministicFactoryAddress, big.NewInt(value), gas, eip7997GasPrice, input)
	signed, err := types.SignTx(tx, types.LatestSignerForChainID(config.ChainID), eip7997Key)
	require.NoError(t, err)
	return signed
}

// eip7997Input is the factory's input: a 32-byte salt followed by the initcode.
func eip7997Input(salt byte, initcode []byte) []byte {
	return append(common.LeftPadBytes([]byte{salt}, 32), initcode...)
}

// eip7997Created is the address that the factory deploys to (EIP-1014).
func eip7997Created(salt byte, initcode []byte) common.Address {
	return crypto.CreateAddress2(params.DeterministicFactoryAddress, common.BytesToHash([]byte{salt}), crypto.Keccak256(initcode))
}

// eip7997AccountRLP is the account as the state trie stores it.
func eip7997AccountRLP(t *testing.T, st *state.StateDB, addr common.Address) []byte {
	t.Helper()
	acc := st.GetAccount(addr)
	require.NotNil(t, acc, "no account at %s", addr.Hex())
	enc, err := rlp.EncodeToBytes(account.NewAccountSerializerWithAccount(acc))
	require.NoError(t, err)
	return enc
}

// eip7997RequireFactory checks the account that EIP-7997 requires, and what it is in Kaia's
// terms: a smart contract account, which has the key AccountKeyFail.
func eip7997RequireFactory(t *testing.T, st *state.StateDB, nonce uint64) {
	t.Helper()
	addr := params.DeterministicFactoryAddress
	require.Equal(t, params.DeterministicFactoryCode, st.GetCode(addr))
	require.Equal(t, eip7997CodeHash, st.GetCodeHash(addr))
	require.Equal(t, nonce, st.GetNonce(addr))
	require.Zero(t, st.GetBalance(addr).Sign())
	require.Equal(t, types.EmptyRootHash, st.GetStorageRoot(addr))
	require.Equal(t, account.SmartContractAccountType, st.GetAccount(addr).Type())
	require.True(t, st.IsProgramAccount(addr))
	// AccountKeyFail.Equal is false for every key, so compare the type.
	require.Equal(t, accountkey.AccountKeyTypeFail, st.GetKey(addr).Type())
}

// TestEIP7997_Constants ties the two constants to the keyless creation transaction: the
// address is where the first contract of the transaction's sender goes, and the code is
// what the transaction's initcode returns (it ends with it; the execution is covered by
// TestEIP7997_KeylessTransaction).
func TestEIP7997_Constants(t *testing.T) {
	tx := eip7997Keyless(t)
	require.Equal(t, eip7997KeylessHash, tx.Hash())
	require.True(t, tx.IsLegacyTransaction())
	require.False(t, tx.Protected(), "the transaction has no chain id")
	require.Nil(t, tx.To())
	require.Zero(t, tx.Nonce())
	require.Zero(t, tx.Value().Sign())
	require.Equal(t, uint64(100_000), tx.Gas())
	require.Equal(t, big.NewInt(100*params.Gkei), tx.GasPrice())
	require.Equal(t, eip7997KeylessCost, tx.Cost())

	// Without a chain id the sender is the same on every network.
	for _, chainID := range []int64{1, 1001, 8217, 9024} {
		sender, err := types.Sender(types.LatestSignerForChainID(big.NewInt(chainID)), tx)
		require.NoError(t, err, "chain id %d", chainID)
		require.Equal(t, eip7997KeylessSigner, sender, "chain id %d", chainID)
	}

	require.Equal(t, params.DeterministicFactoryAddress, crypto.CreateAddress(eip7997KeylessSigner, 0))
	require.Len(t, params.DeterministicFactoryCode, 69)
	require.Equal(t, eip7997CodeHash, crypto.Keccak256Hash(params.DeterministicFactoryCode))
	// The initcode is 14 bytes that return the rest of the data as the code.
	require.Equal(t, params.DeterministicFactoryCode, tx.Data()[14:])
	// The code has no PUSH0 (0x5f), so it runs on every fork that has CREATE2.
	require.NotContains(t, params.DeterministicFactoryCode, byte(vm.PUSH0))
}

// TestEIP7997_KeylessTransaction sends the keyless creation transaction on a chain that
// does not have the factory. It is the first of the two ways the EIP allows, and the way
// Kaia Mainnet and Kairos got the factory.
func TestEIP7997_KeylessTransaction(t *testing.T) {
	// Intrinsic gas since Prague: 53000 for a creation, 16 per non-zero and 4 per zero byte
	// of data (80 and 3), 2 per word of initcode (3). Then the initcode (39) and 200 per
	// byte of code (69). Before Prague a byte of data cost 100, which gave the 75139 of the
	// receipts on Kaia Mainnet and Kairos.
	const wantGas = 53000 + 80*16 + 3*4 + 3*2 + 39 + 69*200
	require.Equal(t, 68137, wantGas)

	for _, fk := range eip7997Forks {
		for _, block := range []int{1, 2, 3} {
			t.Run(fmt.Sprintf("%s, block %d", fk.name, block), func(t *testing.T) {
				tx := eip7997Keyless(t)
				alloc := GenesisAlloc{eip7997KeylessSigner: {Balance: eip7997KeylessCost}}
				c := eip7997Run(t, fk.forkBlock, alloc, 3, func(i int, gen *BlockGen) {
					if i+1 == block {
						gen.AddTx(tx)
					}
				})

				require.False(t, c.stateAt(t, uint64(block-1)).Exist(params.DeterministicFactoryAddress))

				receipt := c.receipts[block-1][0]
				require.Equal(t, types.ReceiptStatusSuccessful, receipt.Status)
				require.Equal(t, params.DeterministicFactoryAddress, receipt.ContractAddress)
				require.Equal(t, uint64(wantGas), receipt.GasUsed)
				intrinsic, err := tx.IntrinsicGas(uint64(block))
				require.NoError(t, err)
				require.Equal(t, uint64(53000+80*16+3*4+3*2), intrinsic)

				st := c.stateAt(t, 3)
				eip7997RequireFactory(t, st, 1)
				require.Equal(t, uint64(1), st.GetNonce(eip7997KeylessSigner))

				// The account is byte for byte the account that a genesis entry makes.
				fromGenesis := eip7997Run(t, fk.forkBlock, GenesisAlloc{params.DeterministicFactoryAddress: eip7997GenesisFactory}, 1, nil)
				require.Equal(t,
					eip7997AccountRLP(t, fromGenesis.stateAt(t, 0), params.DeterministicFactoryAddress),
					eip7997AccountRLP(t, st, params.DeterministicFactoryAddress))
			})
		}
	}
}

// TestEIP7997_GenesisFactory puts the factory into the genesis, the second way the EIP
// allows. The keyless transaction is then of no use: it collides with the account, fails
// and loses its whole gas limit, and the factory stays as it was.
func TestEIP7997_GenesisFactory(t *testing.T) {
	for _, fk := range eip7997Forks {
		t.Run(fk.name, func(t *testing.T) {
			alloc := GenesisAlloc{
				params.DeterministicFactoryAddress: eip7997GenesisFactory,
				eip7997KeylessSigner:               {Balance: eip7997KeylessCost},
			}
			c := eip7997Run(t, fk.forkBlock, alloc, 3, func(i int, gen *BlockGen) {
				if i == 0 {
					gen.AddTx(eip7997Keyless(t))
				}
			})
			genesis := c.stateAt(t, 0)
			eip7997RequireFactory(t, genesis, 1)

			receipt := c.receipts[0][0]
			require.Equal(t, types.ReceiptStatusErrContractAddressCollision, receipt.Status)
			require.Equal(t, uint64(100_000), receipt.GasUsed)

			for number := uint64(1); number <= 3; number++ {
				st := c.stateAt(t, number)
				eip7997RequireFactory(t, st, 1)
				require.Equal(t,
					eip7997AccountRLP(t, genesis, params.DeterministicFactoryAddress),
					eip7997AccountRLP(t, st, params.DeterministicFactoryAddress), "block %d", number)
				require.Equal(t, uint64(1), st.GetNonce(eip7997KeylessSigner))
			}
		})
	}
}

// TestEIP7997_Factory uses the factory in the last block before the fork, in the fork block
// and in the block after it. Each block deploys through it (with a value, which goes to
// the new contract), repeats the same deployment (CREATE2 fails, the factory reverts) and
// sends an input that is too short to hold a salt.
func TestEIP7997_Factory(t *testing.T) {
	const gasLimit = 300_000

	run := func(t *testing.T, forkBlock *big.Int) *eip7997Chain {
		return eip7997Run(t, forkBlock, GenesisAlloc{params.DeterministicFactoryAddress: eip7997GenesisFactory}, 3, func(i int, gen *BlockGen) {
			config := params.TestKaiaConfig("permissionless")
			input := eip7997Input(byte(i+1), eip7997Initcode)
			gen.AddTx(eip7997Call(t, config, gen.TxNonce(eip7997Sender), 7, gasLimit, input))
			gen.AddTx(eip7997Call(t, config, gen.TxNonce(eip7997Sender), 0, gasLimit, input))
			gen.AddTx(eip7997Call(t, config, gen.TxNonce(eip7997Sender), 0, gasLimit, input[:31]))
		})
	}
	with, without := run(t, big.NewInt(eip7997ForkBlock)), run(t, nil)

	for _, c := range []*eip7997Chain{with, without} {
		for i, receipts := range c.receipts {
			number := uint64(i + 1)
			require.Len(t, receipts, 3)
			require.Equal(t, types.ReceiptStatusSuccessful, receipts[0].Status, "block %d", number)
			require.Equal(t, types.ReceiptStatusErrExecutionReverted, receipts[1].Status, "block %d", number)
			// The short input fails before any gas is counted for the copy ("gas uint64
			// overflow"), which has no receipt status of its own on Kaia: 0x02.
			require.Equal(t, types.ReceiptStatusErrDefault, receipts[2].Status, "block %d", number)
			require.Equal(t, uint64(gasLimit), receipts[2].GasUsed, "block %d", number)

			st := c.stateAt(t, number)
			created := eip7997Created(byte(number), eip7997Initcode)
			require.Equal(t, eip7997Runtime, st.GetCode(created), "block %d", number)
			require.Equal(t, uint64(7), st.GetBalance(created).Uint64(), "block %d", number)
			require.Equal(t, uint64(1), st.GetNonce(created), "block %d", number)
			// One more contract per block. Only a successful CREATE2 raises the nonce: the
			// two failed calls are reverted as a whole.
			eip7997RequireFactory(t, st, 1+number)
		}
	}

	// The fork changes nothing: the same gas and the same state on both chains. (The fork
	// block and the block after it are not the same blocks, because EIP-7708 adds a log
	// for the 7 that the first transaction sends.)
	for i := range with.blocks {
		require.Equal(t, without.blocks[i].Root(), with.blocks[i].Root(), "state root of block %d", i+1)
		for j := range with.receipts[i] {
			require.Equal(t, without.receipts[i][j].GasUsed, with.receipts[i][j].GasUsed, "block %d tx %d", i+1, j)
		}
	}
	require.Equal(t, without.blocks[0].Hash(), with.blocks[0].Hash())
}

// TestEIP7997_FactoryReturnData calls the factory in the EVM, with the rules of the last
// block before the fork and of the fork block, to see what a receipt does not show: the
// returned data and the error.
func TestEIP7997_FactoryReturnData(t *testing.T) {
	const gas = 300_000
	config := params.TestKaiaConfig("permissionless")
	config.AmsterdamCompatibleBlock = big.NewInt(eip7997ForkBlock)

	for _, number := range []int64{eip7997ForkBlock - 1, eip7997ForkBlock} {
		newEVM := func(t *testing.T) (*vm.EVM, *state.StateDB) {
			st, err := state.New(types.EmptyRootHash, state.NewDatabase(database.NewMemoryDBManager()), nil, nil)
			require.NoError(t, err)
			rules := config.Rules(big.NewInt(number))
			require.Equal(t, number == eip7997ForkBlock, rules.IsAmsterdam)
			st.CreateSmartContractAccount(params.DeterministicFactoryAddress, params.CodeFormatEVM, rules)
			require.NoError(t, st.SetCode(params.DeterministicFactoryAddress, params.DeterministicFactoryCode))
			st.SetNonce(params.DeterministicFactoryAddress, 1)
			st.AddBalance(eip7997Sender, big.NewInt(params.KAIA))

			header := &types.Header{Number: big.NewInt(number), Time: big.NewInt(0), BlockScore: big.NewInt(0), Rewardbase: eip7997Rewardbase}
			txContext := vm.TxContext{Origin: eip7997Sender, GasPrice: eip7997GasPrice}
			return vm.NewEVM(NewEVMBlockContext(header, nil, &eip7997Rewardbase), txContext, st, config, &vm.Config{}), st
		}
		call := func(evm *vm.EVM, input []byte, value int64) ([]byte, uint64, error) {
			return evm.Call(vm.AccountRef(eip7997Sender), params.DeterministicFactoryAddress, input, gas, big.NewInt(value))
		}
		name := map[bool]string{false: "before the fork", true: "in the fork block"}[number == eip7997ForkBlock]

		t.Run("deployment "+name, func(t *testing.T) {
			evm, st := newEVM(t)
			created := eip7997Created(0x42, eip7997Initcode)

			ret, left, err := call(evm, eip7997Input(0x42, eip7997Initcode), 5)
			require.NoError(t, err)
			require.Equal(t, created.Bytes(), ret, "the address in exactly 20 bytes, without padding")
			require.Equal(t, eip7997Runtime, st.GetCode(created))
			require.Equal(t, uint64(5), st.GetBalance(created).Uint64())
			require.Zero(t, st.GetBalance(params.DeterministicFactoryAddress).Sign())
			require.Equal(t, uint64(2), st.GetNonce(params.DeterministicFactoryAddress))
			require.Positive(t, left)

			// The same salt and initcode again: CREATE2 gives 0 and the factory reverts
			// with empty return data. The failed creation takes all the gas it was given
			// (all but one 64th of what was left), the rest comes back.
			ret, left, err = call(evm, eip7997Input(0x42, eip7997Initcode), 0)
			require.ErrorIs(t, err, vm.ErrExecutionReverted)
			require.Empty(t, ret)
			require.Positive(t, left)
			require.Less(t, left, uint64(gas/64))
			require.Equal(t, uint64(2), st.GetNonce(params.DeterministicFactoryAddress))
		})

		t.Run("salt without initcode "+name, func(t *testing.T) {
			evm, st := newEVM(t)
			created := eip7997Created(0x42, nil)

			ret, _, err := call(evm, eip7997Input(0x42, nil), 0)
			require.NoError(t, err)
			require.Equal(t, created.Bytes(), ret)
			require.Empty(t, st.GetCode(created))
			require.Equal(t, uint64(1), st.GetNonce(created))
		})

		// Less than 32 bytes of input: the length of the initcode (input size minus 32)
		// wraps around to almost 2^256 and the copy cannot be paid for. The EIP says the
		// call "should revert"; what happens is an exceptional halt that takes all the gas
		// and returns nothing.
		for _, size := range []int{0, 1, 31} {
			t.Run(fmt.Sprintf("input of %d bytes %s", size, name), func(t *testing.T) {
				evm, st := newEVM(t)
				ret, left, err := call(evm, make([]byte, size), 0)
				require.EqualError(t, err, "gas uint64 overflow", "input of %d bytes", size)
				require.Empty(t, ret)
				require.Zero(t, left)
				require.Equal(t, uint64(1), st.GetNonce(params.DeterministicFactoryAddress))
			})
		}
	}
}

// TestEIP7997_NoStateChangeAtFork pins what the EIP says about the fork block: "Client
// software MUST NOT check for the existence of the contract at the fork boundary", and an
// insertion at the fork ("irregular state transition") is outside the EIP. Whatever is at
// the factory's address stays as it is, and the state of every block is the same as on a
// chain without the fork.
func TestEIP7997_NoStateChangeAtFork(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alloc GenesisAlloc
	}{
		{"no account at the address", nil},
		{"the factory", GenesisAlloc{params.DeterministicFactoryAddress: eip7997GenesisFactory}},
		{"the factory with a higher nonce", GenesisAlloc{params.DeterministicFactoryAddress: {Nonce: 2552, Code: params.DeterministicFactoryCode, Balance: new(big.Int)}}},
		{"another contract", GenesisAlloc{params.DeterministicFactoryAddress: {Nonce: 7, Code: []byte{byte(vm.PUSH1), 0, byte(vm.STOP)}, Balance: new(big.Int)}}},
		{"the code without a nonce", GenesisAlloc{params.DeterministicFactoryAddress: {Code: params.DeterministicFactoryCode, Balance: new(big.Int)}}},
		{"an account with a balance only", GenesisAlloc{params.DeterministicFactoryAddress: {Balance: big.NewInt(1)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			with := eip7997Run(t, big.NewInt(eip7997ForkBlock), tc.alloc, 3, nil)
			without := eip7997Run(t, nil, tc.alloc, 3, nil)

			addr := params.DeterministicFactoryAddress
			genesis := with.stateAt(t, 0)
			for number := uint64(1); number <= 3; number++ {
				require.Equal(t, without.blocks[number-1].Root(), with.blocks[number-1].Root(), "state root of block %d", number)
				require.Equal(t, without.blocks[number-1].Hash(), with.blocks[number-1].Hash(), "hash of block %d", number)

				st := with.stateAt(t, number)
				if tc.alloc == nil {
					require.False(t, st.Exist(addr), "block %d", number)
					require.Empty(t, st.GetCode(addr), "block %d", number)
					continue
				}
				require.Equal(t, eip7997AccountRLP(t, genesis, addr), eip7997AccountRLP(t, st, addr), "block %d", number)
				require.Equal(t, tc.alloc[addr].Code, st.GetCode(addr), "block %d", number)
				require.Equal(t, tc.alloc[addr].Nonce, st.GetNonce(addr), "block %d", number)
			}
		})
	}
}

// TestTxPool_EIP7997KeylessTransaction shows what the keyless transaction needs from a Kaia
// network to get into the pool: the fixed gas price of 100 gkei must not be below the base
// fee (the KIP-71 range is 25 to 750 gkei by default), and before the Magma fork it has to
// be exactly the unit price. The missing chain id is accepted.
func TestTxPool_EIP7997KeylessTransaction(t *testing.T) {
	keylessPrice := big.NewInt(100 * params.Gkei)
	newPool := func(t *testing.T, config *params.ChainConfig, balance *big.Int) *TxPool {
		require.NoError(t, fork.SetHardForkBlockNumberConfig(config))
		t.Cleanup(func() { require.NoError(t, fork.SetHardForkBlockNumberConfig(params.TestChainConfig)) })
		pool, _ := setupTxPoolWithConfig(config)
		t.Cleanup(pool.Stop)
		pool.currentState.AddBalance(eip7997KeylessSigner, balance)
		return pool
	}

	for _, fk := range []struct {
		name      string
		forkBlock *big.Int
	}{
		{"before the fork", big.NewInt(2)},
		{"after the fork", big.NewInt(1)},
		{"without the fork", nil},
	} {
		t.Run(fk.name, func(t *testing.T) {
			config := params.TestKaiaConfig("permissionless")
			config.AmsterdamCompatibleBlock = fk.forkBlock
			pool := newPool(t, config, eip7997KeylessCost)
			tx := eip7997Keyless(t)

			for _, baseFee := range []int64{25 * params.Gkei, 100 * params.Gkei} {
				pool.SetBaseFee(big.NewInt(baseFee))
				require.NoError(t, pool.validateTx(tx), "base fee %d", baseFee)
			}
			for _, baseFee := range []int64{100*params.Gkei + 1, 750 * params.Gkei} {
				pool.SetBaseFee(big.NewInt(baseFee))
				require.ErrorIs(t, pool.validateTx(tx), ErrGasPriceBelowBaseFee, "base fee %d", baseFee)
			}
		})
	}

	t.Run("the sender needs gas limit times gas price", func(t *testing.T) {
		short := new(big.Int).Sub(eip7997KeylessCost, common.Big1)
		pool := newPool(t, params.TestKaiaConfig("permissionless"), short)
		pool.SetBaseFee(big.NewInt(25 * params.Gkei))
		require.ErrorIs(t, pool.validateTx(eip7997Keyless(t)), ErrInsufficientFundsFrom)
	})

	t.Run("before Magma the gas price must be the unit price", func(t *testing.T) {
		config := params.TestKaiaConfig("ethTxType")
		pool := newPool(t, config, eip7997KeylessCost)
		pool.SetBaseFee(big.NewInt(25 * params.Gkei))
		require.ErrorIs(t, pool.validateTx(eip7997Keyless(t)), ErrInvalidUnitPrice)
		pool.SetBaseFee(keylessPrice)
		require.NoError(t, pool.validateTx(eip7997Keyless(t)))
	})
}
