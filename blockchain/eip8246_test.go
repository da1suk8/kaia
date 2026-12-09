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
	"fmt"
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/blockchain/types/accountkey"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/kerrors"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/stretchr/testify/require"
)

// The EIP-8246 tests use the chain of the EIP-7708 tests: block 1 is the last block before
// the Amsterdam fork, block 2 is the fork block, and both get the same transactions.
const eip8246ForkBlock = eip7708ForkBlock

var eip8246Slot = common.HexToHash("0x05")

// eip8246RequireBalanceOnly checks every field of the account that EIP-8246 leaves behind,
// including the ones that only Kaia has. The account must be the one that a plain transfer
// of the same amount to an unused address creates.
func eip8246RequireBalanceOnly(t *testing.T, st *state.StateDB, addr common.Address, balance uint64, name string) {
	require.True(t, st.Exist(addr), name)
	require.Equal(t, balance, st.GetBalance(addr).Uint64(), name)
	require.Zero(t, st.GetNonce(addr), name)
	require.Zero(t, st.GetCodeSize(addr), name)
	require.Equal(t, types.EmptyCodeHash, st.GetCodeHash(addr), name)
	require.Equal(t, common.Hash{}, st.GetState(addr, eip8246Slot), name)
	require.Equal(t, types.EmptyRootHash, st.GetStorageRoot(addr), name)
	require.False(t, st.IsContractAccount(addr), name)
	require.False(t, st.IsContractAvailable(addr), name)

	acc := st.GetAccount(addr)
	require.Equal(t, account.ExternallyOwnedAccountType, acc.Type(), name)
	require.True(t, accountkey.NewAccountKeyLegacy().Equal(st.GetKey(addr)), name)

	funded, err := account.NewAccountWithMap(account.ExternallyOwnedAccountType, map[account.AccountValueKeyType]interface{}{
		account.AccountValueKeyBalance: new(big.Int).SetUint64(balance),
	})
	require.NoError(t, err)
	want, err := rlp.EncodeToBytes(account.NewAccountSerializerWithAccount(funded))
	require.NoError(t, err)
	have, err := rlp.EncodeToBytes(account.NewAccountSerializerWithAccount(acc))
	require.NoError(t, err)
	require.Equal(t, want, have, "%s: the account differs from an address that was only funded", name)
}

// eip8246RequireSnapshot checks that the state snapshot of the importing node, which has to
// see the self-destruction and what replaces it, agrees with the trie in every block.
func eip8246RequireSnapshot(t *testing.T, res *eip7708Result) {
	require.NotNil(t, res.chain.snaps)
	for _, block := range res.blocks {
		require.NoError(t, res.chain.snaps.Verify(block.Root()), "block %d", block.NumberU64())
	}
}

// The code of a child of the scripted cases: without call data it accepts the value, with
// call data it self-destructs to the address in the first word.
var eip8246Runtime = []byte{
	byte(vm.CALLDATASIZE), byte(vm.PUSH1), 5, byte(vm.JUMPI), byte(vm.STOP),
	byte(vm.JUMPDEST), byte(vm.PUSH1), 0, byte(vm.CALLDATALOAD), byte(vm.SELFDESTRUCT),
}

// eip8246Deployer is initcode that runs prefix and then deploys eip8246Runtime.
func eip8246Deployer(prefix ...byte) []byte {
	code := append([]byte{}, prefix...)
	code = append(code, byte(vm.PUSH10))
	code = append(code, eip8246Runtime...)
	return append(code, byte(vm.PUSH1), 0, byte(vm.MSTORE), byte(vm.PUSH1), 10, byte(vm.PUSH1), 22, byte(vm.RETURN))
}

// The steps of a factory. Its memory: 0x00 the child created last, 0x20 the call data
// word, 0x40 the initcode, 0x80 a child kept by eip8246Keep.

// eip8246Create creates a child with the value and stores its address.
func eip8246Create(op vm.OpCode, value byte, initcode []byte) []byte {
	if len(initcode) > 32 {
		panic("initcode does not fit into one word")
	}
	word := make([]byte, 32)
	copy(word, initcode)
	code := append([]byte{byte(vm.PUSH32)}, word...)
	code = append(code, byte(vm.PUSH1), 0x40, byte(vm.MSTORE))
	if op == vm.CREATE2 {
		code = append(code, byte(vm.PUSH1), 1) // salt
	}
	return append(code,
		byte(vm.PUSH1), byte(len(initcode)), byte(vm.PUSH1), 0x40, byte(vm.PUSH1), value, byte(op),
		byte(vm.PUSH1), 0, byte(vm.MSTORE))
}

// eip8246Call calls the child created last with the value and inSize bytes of call data.
// gas is the gas of the call; without it the call gets all the gas.
func eip8246Call(value, inSize byte, gas ...byte) []byte {
	code := []byte{
		byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), inSize, byte(vm.PUSH1), 0x20,
		byte(vm.PUSH1), value, byte(vm.PUSH1), 0, byte(vm.MLOAD),
	}
	if len(gas) == 0 {
		code = append(code, byte(vm.GAS))
	} else {
		code = append(code, byte(vm.PUSH1), gas[0])
	}
	return append(code, byte(vm.CALL), byte(vm.POP))
}

// eip8246Send sends the value to the child, which accepts it.
func eip8246Send(value byte) []byte { return eip8246Call(value, 0) }

// eip8246DestructTo makes the child self-destruct to the address.
func eip8246DestructTo(to common.Address, gas ...byte) []byte {
	code := append([]byte{byte(vm.PUSH20)}, to.Bytes()...)
	code = append(code, byte(vm.PUSH1), 0x20, byte(vm.MSTORE))
	return append(code, eip8246Call(0, 0x20, gas...)...)
}

// eip8246DestructSelf makes the child self-destruct to itself.
func eip8246DestructSelf(gas ...byte) []byte {
	code := []byte{byte(vm.PUSH1), 0, byte(vm.MLOAD), byte(vm.PUSH1), 0x20, byte(vm.MSTORE)}
	return append(code, eip8246Call(0, 0x20, gas...)...)
}

// eip8246Keep remembers the child created last; eip8246DestructToKept makes a later child
// self-destruct to it.
func eip8246Keep() []byte {
	return []byte{byte(vm.PUSH1), 0, byte(vm.MLOAD), byte(vm.PUSH1), 0x80, byte(vm.MSTORE)}
}

func eip8246DestructToKept() []byte {
	code := []byte{byte(vm.PUSH1), 0x80, byte(vm.MLOAD), byte(vm.PUSH1), 0x20, byte(vm.MSTORE)}
	return append(code, eip8246Call(0, 0x20)...)
}

func eip8246Script(steps ...[]byte) []byte {
	var code []byte
	for _, step := range steps {
		code = append(code, step...)
	}
	return append(code, byte(vm.STOP))
}

// eip8246Want is what one block leaves of the first child that a factory created in it.
type eip8246Want struct {
	child       uint64 // the balance of the child's address after the block
	alive       bool   // the child is still a contract
	beneficiary uint64 // what the beneficiary received in the block
	burnt       uint64 // what disappeared in the block
}

type eip8246Case struct {
	name string
	// code returns the code of the factory. The transaction sends 20 to the factory.
	code func(beneficiary common.Address) []byte
	// creator is the account that creates the child, if it is not the factory.
	creator *common.Address
	// create2 is the initcode of the child if it is created with CREATE2 (salt 1). Its
	// address is then the same in both blocks.
	create2       []byte
	before, after eip8246Want
}

// TestEIP8246_Selfdestruct runs the SELFDESTRUCT sequences of the EIP's test case list in the
// last block before the fork and in the fork block. Before the fork the balance that a
// contract created in the same transaction still has when the transaction ends is burnt and
// the account is deleted; from the fork on nothing is burnt and the balance stays at the
// address, in an account without code, storage and nonce.
func TestEIP8246_Selfdestruct(t *testing.T) {
	var (
		self      = []byte{byte(vm.ADDRESS), byte(vm.SELFDESTRUCT)}
		deploy    = eip8246Create(vm.CREATE, 5, eip8246Deployer())
		deployNil = eip8246Create(vm.CREATE, 0, eip8246Deployer())
		// The child writes a storage slot and creates a contract itself (nonce 2).
		deployUsed = eip8246Create(vm.CREATE, 5, eip8246Deployer(
			byte(vm.PUSH1), 0x2a, byte(vm.PUSH1), 5, byte(vm.SSTORE),
			byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.CREATE), byte(vm.POP),
		))
		inner = common.HexToAddress("0x82460000000000000000000000000000000000ff")
		// inner creates a child that self-destructs to itself, and reverts. outer calls
		// inner with value 5.
		innerCode = append(eip8246Create(vm.CREATE, 5, self), byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.REVERT))
		outerCode = append(append([]byte{
			byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 5, byte(vm.PUSH20),
		}, inner.Bytes()...), byte(vm.GAS), byte(vm.CALL), byte(vm.POP), byte(vm.STOP))
	)
	script := func(steps ...func(b common.Address) []byte) func(common.Address) []byte {
		return func(b common.Address) []byte {
			var code [][]byte
			for _, step := range steps {
				code = append(code, step(b))
			}
			return eip8246Script(code...)
		}
	}
	fixed := func(code []byte) func(common.Address) []byte { return func(common.Address) []byte { return code } }
	var (
		create     = fixed(deploy)
		toSelf     = fixed(eip8246DestructSelf())
		toOther    = func(b common.Address) []byte { return eip8246DestructTo(b) }
		send3      = fixed(eip8246Send(3))
		send4      = fixed(eip8246Send(4))
		initSelf   = fixed(eip8246Create(vm.CREATE, 5, self))
		initOther  = func(b common.Address) []byte { return eip8246Create(vm.CREATE, 5, eip7708SelfdestructCode(b)) }
		init2Self  = fixed(eip8246Create(vm.CREATE2, 5, self))
		createUsed = fixed(deployUsed)
	)
	cases := []eip8246Case{
		// SELFDESTRUCT in the initcode.
		{name: "initcode, to itself", code: script(initSelf), before: eip8246Want{burnt: 5}, after: eip8246Want{child: 5}},
		{name: "initcode, to another account", code: script(initOther), before: eip8246Want{beneficiary: 5}, after: eip8246Want{beneficiary: 5}},
		{name: "initcode of CREATE2, to itself", code: script(init2Self), create2: self, before: eip8246Want{burnt: 5}, after: eip8246Want{child: 5}},
		// SELFDESTRUCT in the deployed code, called in the creating transaction.
		{name: "to itself", code: script(create, toSelf), before: eip8246Want{burnt: 5}, after: eip8246Want{child: 5}},
		{name: "to itself, to itself", code: script(create, toSelf, toSelf), before: eip8246Want{burnt: 5}, after: eip8246Want{child: 5}},
		{name: "to itself, to another account", code: script(create, toSelf, toOther), before: eip8246Want{burnt: 5}, after: eip8246Want{beneficiary: 5}},
		{name: "to another account, to itself", code: script(create, toOther, toSelf), before: eip8246Want{beneficiary: 5}, after: eip8246Want{beneficiary: 5}},
		// Value that arrives after the mark.
		{name: "to another account, value", code: script(create, toOther, send3), before: eip8246Want{beneficiary: 5, burnt: 3}, after: eip8246Want{beneficiary: 5, child: 3}},
		{name: "to another account, value, value", code: script(create, toOther, send3, send4), before: eip8246Want{beneficiary: 5, burnt: 7}, after: eip8246Want{beneficiary: 5, child: 7}},
		{name: "to another account, value, to another account", code: script(create, toOther, send3, toOther), before: eip8246Want{beneficiary: 8}, after: eip8246Want{beneficiary: 8}},
		{name: "to another account, value, to itself", code: script(create, toOther, send3, toSelf), before: eip8246Want{beneficiary: 5, burnt: 3}, after: eip8246Want{beneficiary: 5, child: 3}},
		{name: "to itself, value", code: script(create, toSelf, send3), before: eip8246Want{burnt: 8}, after: eip8246Want{child: 8}},
		{name: "to itself, value, value", code: script(create, toSelf, send3, send4), before: eip8246Want{burnt: 12}, after: eip8246Want{child: 12}},
		{name: "to itself, value, to another account", code: script(create, toSelf, send3, toOther), before: eip8246Want{burnt: 5, beneficiary: 3}, after: eip8246Want{beneficiary: 8}},
		{name: "to itself, value, to itself", code: script(create, toSelf, send3, toSelf), before: eip8246Want{burnt: 8}, after: eip8246Want{child: 8}},
		{
			// The value comes from the SELFDESTRUCT of a second child.
			name:   "to another account, value through SELFDESTRUCT",
			code:   script(fixed(deployNil), toOther, fixed(eip8246Keep()), fixed(eip8246Create(vm.CREATE, 4, eip8246Deployer())), fixed(eip8246DestructToKept())),
			before: eip8246Want{burnt: 4}, after: eip8246Want{child: 4},
		},
		// Storage and a nonce above 1 do not survive.
		{name: "storage and nonce, to itself", code: script(createUsed, toSelf), before: eip8246Want{burnt: 5}, after: eip8246Want{child: 5}},
		{name: "storage and nonce, to another account", code: script(createUsed, toOther), before: eip8246Want{beneficiary: 5}, after: eip8246Want{beneficiary: 5}},
		// What EIP-8246 does not change.
		{name: "no balance, to itself", code: script(fixed(deployNil), toSelf)},
		{name: "out of gas", code: script(create, fixed(eip8246DestructSelf(100))), before: eip8246Want{child: 5, alive: true}, after: eip8246Want{child: 5, alive: true}},
		{name: "reverted", code: fixed(outerCode), creator: &inner},
	}

	var (
		one         = big.NewInt(1)
		alloc       = GenesisAlloc{inner: {Balance: new(big.Int), Code: innerCode}}
		factory     = func(i int) common.Address { return common.BytesToAddress([]byte{0x82, 0x46, 0x01, byte(i)}) }
		beneficiary = func(i int) common.Address { return common.BytesToAddress([]byte{0x82, 0x46, 0x02, byte(i)}) }
		txs         = make([]eip7708Case, 0, len(cases))
	)
	for i, c := range cases {
		// The beneficiary exists already, so that the gas of the two blocks is the same.
		alloc[beneficiary(i)] = GenesisAccount{Balance: one}
		alloc[factory(i)] = GenesisAccount{Balance: new(big.Int), Code: c.code(beneficiary(i))}
		to := factory(i)
		txs = append(txs, eip7708Case{name: c.name, tx: eip7708Legacy(&to, 20, nil)})
	}
	res := eip7708Run(t, big.NewInt(eip8246ForkBlock), alloc, txs)
	noFork := eip7708Run(t, nil, alloc, txs)

	for b, block := range res.blocks {
		var (
			after     = block.NumberU64() >= eip8246ForkBlock
			pre, post = res.pre[b], res.post[b]
			imported  *state.StateDB
		)
		imported, err := res.chain.StateAt(block.Root())
		require.NoError(t, err)
		for i, c := range cases {
			var (
				name    = fmt.Sprintf("%s, block %d", c.name, block.NumberU64())
				want    = map[bool]eip8246Want{false: c.before, true: c.after}[after]
				creator = factory(i)
			)
			if c.creator != nil {
				creator = *c.creator
			}
			child := crypto.CreateAddress(creator, pre.GetNonce(creator))
			if c.create2 != nil {
				child = crypto.CreateAddress2(creator, common.BigToHash(big.NewInt(1)), crypto.Keccak256(c.create2))
			}

			require.Equal(t, types.ReceiptStatusSuccessful, res.receipts[b][i].Status, name)
			require.Equal(t, res.receipts[0][i].GasUsed, res.receipts[b][i].GasUsed, "%s: gas used", name)
			require.Equal(t, noFork.receipts[b][i].GasUsed, res.receipts[b][i].GasUsed, "%s: gas used without the fork", name)

			require.Equal(t, want.child, post.GetBalance(child).Uint64(), "%s: balance of the child", name)
			require.Equal(t, want.child, imported.GetBalance(child).Uint64(), "%s: balance of the child on the importing node", name)
			switch {
			case want.alive:
				require.Equal(t, account.SmartContractAccountType, post.GetAccount(child).Type(), name)
				require.Equal(t, eip8246Runtime, post.GetCode(child), name)
				require.Equal(t, uint64(1), post.GetNonce(child), name)
			case want.child != 0:
				require.True(t, after, "%s: a balance is kept before the fork", name)
				eip8246RequireBalanceOnly(t, post, child, want.child, name)
				eip8246RequireBalanceOnly(t, imported, child, want.child, name+" on the importing node")
			default:
				require.False(t, post.Exist(child), "%s: the child exists", name)
				require.False(t, imported.Exist(child), "%s: the child exists on the importing node", name)
			}

			// Where the 20 of the transaction are after the block.
			var (
				received = new(big.Int).Sub(post.GetBalance(beneficiary(i)), pre.GetBalance(beneficiary(i))).Uint64()
				held     = new(big.Int).Sub(post.GetBalance(factory(i)), pre.GetBalance(factory(i))).Uint64()
			)
			require.Equal(t, want.beneficiary, received, "%s: the beneficiary received", name)
			require.Equal(t, want.burnt, 20-held-received-want.child, "%s: burnt", name)
			if after {
				require.Zero(t, want.burnt, "%s: EIP-8246 burns nothing", name)
			}
		}
	}
	// Nothing changes before the fork block: block 1 is the same block with and without the
	// fork. In the fork block the receipts differ through EIP-7708 and the state through
	// EIP-8246.
	require.Equal(t, noFork.blocks[0].Hash(), res.blocks[0].Hash(), "the block before the fork changed")
	require.NotEqual(t, noFork.blocks[1].Root(), res.blocks[1].Root())
	eip8246RequireSnapshot(t, res)
	eip8246RequireSnapshot(t, noFork)
}

// TestEIP8246_SelfdestructNoBurn is go-ethereum's test of the same name (core/eip8246_test.go):
// a creation transaction whose initcode stores a value and self-destructs to itself. It is
// sent as a legacy transaction and as a Kaia smart contract deploy transaction.
func TestEIP8246_SelfdestructNoBurn(t *testing.T) {
	// Init code: SSTORE(5, 0x2a); ADDRESS; SELFDESTRUCT.
	initcode := []byte{0x60, 0x2a, 0x60, 0x05, 0x55, 0x30, 0xff}
	txs := []eip7708Case{
		{name: "legacy", tx: eip7708Legacy(nil, 1_000_000, initcode)},
		{name: "smart contract deploy", tx: func(t *testing.T, _ *BlockGen, nonce uint64) *types.Transaction {
			return eip7708Sign(t, &types.TxInternalDataSmartContractDeploy{
				AccountNonce: nonce, Price: eip7708GasPrice, GasLimit: 500_000, Amount: big.NewInt(1_000_000),
				From: eip7708Sender, Payload: initcode, CodeFormat: params.CodeFormatEVM,
			})
		}},
	}
	res := eip7708Run(t, big.NewInt(eip8246ForkBlock), GenesisAlloc{}, txs)
	for b, block := range res.blocks {
		for i, tx := range block.Transactions() {
			name := fmt.Sprintf("%s, block %d", txs[i].name, block.NumberU64())
			created := crypto.CreateAddress(eip7708Sender, tx.Nonce())
			require.Equal(t, types.ReceiptStatusSuccessful, res.receipts[b][i].Status, name)
			require.Equal(t, created, res.receipts[b][i].ContractAddress, name)
			if block.NumberU64() < eip8246ForkBlock {
				require.False(t, res.post[b].Exist(created), name)
				continue
			}
			// The balance is preserved, not burnt; nonce 0, no code, no storage.
			eip8246RequireBalanceOnly(t, res.post[b], created, 1_000_000, name)
		}
	}
	eip8246RequireSnapshot(t, res)
}

// TestEIP8246_SelfdestructRefunded is go-ethereum's test of the same name: value sent back to
// an account that self-destructed in the same transaction is retained. The factory funds
// the child twice after its SELFDESTRUCT.
func TestEIP8246_SelfdestructRefunded(t *testing.T) {
	var (
		factory = common.HexToAddress("0xfac8246")
		// go-ethereum uses 0xbeef, which is the reward base of this test chain.
		beneficiary = common.HexToAddress("0xbeef8246")
	)
	// The child initcode selfdestructs to another account. The factory then sends it 7 and
	// 8 after it is marked for selfdestruction.
	childInit := append([]byte{0x73}, beneficiary.Bytes()...)
	childInit = append(childInit, 0xff)
	var word [32]byte
	copy(word[32-len(childInit):], childInit)
	factoryCode := append([]byte{0x7f}, word[:]...)
	factoryCode = append(factoryCode, 0x5f, 0x52) // PUSH0; MSTORE
	// CREATE(value=0, offset=10, length=22), then store the returned address.
	factoryCode = append(factoryCode, 0x60, byte(len(childInit)), 0x60, byte(32-len(childInit)), 0x5f, 0xf0, 0x5f, 0x52)
	for _, amount := range []byte{7, 8} {
		// CALL(child, value=amount) with empty input/output.
		factoryCode = append(factoryCode, 0x5f, 0x5f, 0x5f, 0x5f, 0x60, amount, 0x5f, 0x51, 0x5a, 0xf1, 0x50)
	}
	factoryCode = append(factoryCode, 0x00)

	alloc := GenesisAlloc{factory: {Nonce: 1, Code: factoryCode, Balance: big.NewInt(30)}}
	res := eip7708Run(t, big.NewInt(eip8246ForkBlock), alloc, []eip7708Case{{tx: eip7708Legacy(&factory, 0, nil)}})
	for b, block := range res.blocks {
		child := crypto.CreateAddress(factory, uint64(1+b))
		require.Equal(t, types.ReceiptStatusSuccessful, res.receipts[b][0].Status)
		if block.NumberU64() < eip8246ForkBlock {
			require.False(t, res.post[b].Exist(child))
			continue
		}
		eip8246RequireBalanceOnly(t, res.post[b], child, 15, "refunded child")
	}
	require.Zero(t, res.post[1].GetBalance(factory).Sign())
	require.Zero(t, res.post[1].GetBalance(beneficiary).Sign())
	eip8246RequireSnapshot(t, res)
}

// TestEIP8246_Create2RecreatesBalanceOnly is go-ethereum's test of the same name: the
// balance-only account does not block a CREATE2 to the same address in a later
// transaction. The second creation adds its endowment to the preserved balance, which
// proves that it executed rather than collided. Here the first transaction is also sent
// before the fork.
func TestEIP8246_Create2RecreatesBalanceOnly(t *testing.T) {
	var (
		factory = common.HexToAddress("0xfac8246")
		init    = []byte{0x30, 0xff} // ADDRESS; SELFDESTRUCT
	)
	var word [32]byte
	copy(word[32-len(init):], init)
	factoryCode := append([]byte{0x7f}, word[:]...)
	factoryCode = append(factoryCode,
		0x5f, 0x52, // PUSH0; MSTORE
		0x60, 0x01, // salt
		0x60, byte(len(init)),
		0x60, byte(32-len(init)),
		0x34, // CALLVALUE
		0xf5, // CREATE2
		0x50, // POP
		0x00,
	)
	var salt [32]byte
	salt[31] = 1
	child := crypto.CreateAddress2(factory, salt, crypto.Keccak256(init))

	alloc := GenesisAlloc{factory: {Nonce: 1, Code: factoryCode, Balance: new(big.Int)}}
	values := []uint64{5, 5, 1}
	res := eip7708RunBlocks(t, big.NewInt(eip8246ForkBlock), 3, alloc, func(i int, gen *BlockGen) {
		gen.AddTx(eip7708Legacy(&factory, values[i], nil)(t, gen, gen.TxNonce(eip7708Sender)))
	})
	for b := range res.blocks {
		require.Equal(t, types.ReceiptStatusSuccessful, res.receipts[b][0].Status)
		require.Zero(t, res.post[b].GetBalance(factory).Sign(), "block %d: the creation collided", b+1)
	}
	require.False(t, res.post[0].Exist(child), "before the fork the balance is burnt")
	eip8246RequireBalanceOnly(t, res.post[1], child, 5, "fork block")
	eip8246RequireBalanceOnly(t, res.post[2], child, 6, "block after the fork")
	eip8246RequireSnapshot(t, res)
}

// TestEIP8246_Redeploy follows one balance-only account over several blocks: what can
// send to it, that anyone who can repeat the CREATE2 gets its balance, and that CREATE
// reaches the address again when the creator's nonce repeats.
func TestEIP8246_Redeploy(t *testing.T) {
	var (
		sender      = eip7708Sender
		factory     = common.HexToAddress("0x8246000000000000000000000000000000000301")
		root        = common.HexToAddress("0x8246000000000000000000000000000000000302")
		beneficiary = common.HexToAddress("0x8246000000000000000000000000000000000303")
		signer      = types.LatestSignerForChainID(params.TestChainConfig.ChainID)
		salt        = common.BigToHash(big.NewInt(1))
	)
	// The child of factory: with an endowment it self-destructs to itself, without one to
	// the beneficiary.
	init := []byte{
		byte(vm.CALLVALUE), byte(vm.ISZERO), byte(vm.PUSH1), 7, byte(vm.JUMPI),
		byte(vm.ADDRESS), byte(vm.SELFDESTRUCT), byte(vm.JUMPDEST),
	}
	init = append(init, eip7708SelfdestructCode(beneficiary)...)
	// create2 is "CREATE2(value: CALLVALUE, salt: 1, initcode)".
	create2 := func(initcode []byte) []byte {
		word := make([]byte, 32)
		copy(word, initcode)
		code := append([]byte{byte(vm.PUSH32)}, word...)
		return append(code,
			byte(vm.PUSH1), 0x40, byte(vm.MSTORE),
			byte(vm.PUSH1), 1, byte(vm.PUSH1), byte(len(initcode)), byte(vm.PUSH1), 0x40, byte(vm.CALLVALUE), byte(vm.CREATE2),
			byte(vm.POP), byte(vm.STOP))
	}
	child := crypto.CreateAddress2(factory, salt, crypto.Keccak256(init))

	// root creates a second factory with CREATE2. That factory creates its child with
	// CREATE and self-destructs, so the next transaction creates both again: the factory
	// with nonce 1, and therefore the child at the same address.
	init2 := []byte{
		byte(vm.PUSH2), byte(vm.ADDRESS), byte(vm.SELFDESTRUCT), byte(vm.PUSH1), 0, byte(vm.MSTORE),
		byte(vm.PUSH1), 2, byte(vm.PUSH1), 30, byte(vm.CALLVALUE), byte(vm.CREATE), byte(vm.POP),
		byte(vm.CALLER), byte(vm.SELFDESTRUCT),
	}
	factory2 := crypto.CreateAddress2(root, salt, crypto.Keccak256(init2))
	child2 := crypto.CreateAddress(factory2, 1)

	alloc := GenesisAlloc{
		factory:     {Balance: new(big.Int), Code: create2(init)},
		root:        {Balance: new(big.Int), Code: create2(init2)},
		beneficiary: {Balance: big.NewInt(1)},
	}
	legacy := func(gen *BlockGen, to common.Address, value uint64) {
		gen.AddTx(eip7708Legacy(&to, value, nil)(t, gen, gen.TxNonce(sender)))
	}
	res := eip7708RunBlocks(t, big.NewInt(eip8246ForkBlock), 4, alloc, func(i int, gen *BlockGen) {
		switch i {
		case 0, 1: // the last block before the fork and the fork block
			legacy(gen, factory, 5)
			legacy(gen, root, 5)
		case 2:
			// A Kaia value transfer and an Ethereum transaction to the balance-only account.
			gen.AddTx(eip7708Sign(t, &types.TxInternalDataValueTransfer{
				AccountNonce: gen.TxNonce(sender), Price: eip7708GasPrice, GasLimit: 500_000, Recipient: child, Amount: big.NewInt(2), From: sender,
			}))
			legacy(gen, child, 1)
			// The same CREATE2 again, with an endowment: the new contract has 5 + 2 + 1 + 4
			// and keeps them.
			legacy(gen, factory, 4)
			// The same CREATE again.
			legacy(gen, root, 2)
		case 3:
			// The same CREATE2 without an endowment: the new contract sends everything to
			// the beneficiary. Then the address is unused again.
			legacy(gen, factory, 0)
			legacy(gen, factory, 3)
		}
	})
	for b, receipts := range res.receipts {
		for i, receipt := range receipts {
			require.Equal(t, types.ReceiptStatusSuccessful, receipt.Status, "block %d transaction %d", b+1, i)
		}
		// A creation that collides leaves its endowment with the creator.
		require.Zero(t, res.post[b].GetBalance(factory).Sign(), "block %d: CREATE2 collided", b+1)
		require.Zero(t, res.post[b].GetBalance(root).Sign(), "block %d", b+1)
		require.Zero(t, res.post[b].GetBalance(factory2).Sign(), "block %d: CREATE collided", b+1)
		require.False(t, res.post[b].Exist(factory2), "block %d", b+1)
	}
	// Before the fork both balances are burnt.
	require.False(t, res.post[0].Exist(child))
	require.False(t, res.post[0].Exist(child2))
	// The fork block.
	eip8246RequireBalanceOnly(t, res.post[1], child, 5, "CREATE2 child in the fork block")
	eip8246RequireBalanceOnly(t, res.post[1], child2, 5, "CREATE child in the fork block")
	// Block 3: both addresses were deployed to again and are balance-only accounts again.
	eip8246RequireBalanceOnly(t, res.post[2], child, 12, "CREATE2 child after the redeployment")
	eip8246RequireBalanceOnly(t, res.post[2], child2, 7, "CREATE child after the redeployment")
	// Block 4: the redeployment took the 12; the 3 of the last transaction are a new remnant.
	require.Equal(t, uint64(1+12), res.post[3].GetBalance(beneficiary).Uint64())
	eip8246RequireBalanceOnly(t, res.post[3], child, 3, "CREATE2 child at the end")

	// The transaction types that Kaia checks against the recipient's account, on the state
	// of the fork block: a value transfer is valid (it is in block 3), a smart contract
	// execution is not, because the account has no code.
	post := res.post[1]
	execution := eip7708Sign(t, &types.TxInternalDataSmartContractExecution{
		AccountNonce: post.GetNonce(sender), Price: eip7708GasPrice, GasLimit: 500_000, Recipient: child, Amount: big.NewInt(1), From: sender,
	})
	require.ErrorIs(t, execution.Validate(post, signer, eip8246ForkBlock+1, false), kerrors.ErrToMustBeEOAWithCodeOrSCA)
	transfer := eip7708Sign(t, &types.TxInternalDataValueTransfer{
		AccountNonce: post.GetNonce(sender), Price: eip7708GasPrice, GasLimit: 500_000, Recipient: child, Amount: big.NewInt(1), From: sender,
	})
	require.NoError(t, transfer.Validate(post, signer, eip8246ForkBlock+1, false))
	eip8246RequireSnapshot(t, res)
}
