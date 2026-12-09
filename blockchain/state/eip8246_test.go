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

package state

import (
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/blockchain/types/accountkey"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/require"
)

var (
	eip8246Addr  = common.HexToAddress("0x8246000000000000000000000000000000000001")
	eip8246Other = common.HexToAddress("0x8246000000000000000000000000000000000002")
	eip8246Slot  = common.HexToHash("0x05")
	eip8246Rules = params.Rules{IsIstanbul: true, IsLondon: true}
)

// eip8246Contract creates a contract in the "current transaction" of a fresh state: nonce 2,
// code, one storage slot and the given balance.
func eip8246Contract(t *testing.T, balance int64) *StateDB {
	s, err := New(common.Hash{}, NewDatabase(database.NewMemoryDBManager()), nil, nil)
	require.NoError(t, err)
	// An account that exists already, so that the tries are not empty.
	s.AddBalance(eip8246Other, big.NewInt(1))
	s.Finalise(true, true)

	s.CreateSmartContractAccount(eip8246Addr, params.CodeFormatEVM, eip8246Rules)
	s.SetNonce(eip8246Addr, 2)
	s.AddBalance(eip8246Addr, big.NewInt(balance))
	require.NoError(t, s.SetCode(eip8246Addr, []byte{0x30, 0xff}))
	s.SetState(eip8246Addr, eip8246Slot, common.HexToHash("0x2a"))
	return s
}

// eip8246Funded is the state in which the address never had a contract and received the
// balance by a plain transfer.
func eip8246Funded(t *testing.T, balance int64) *StateDB {
	s, err := New(common.Hash{}, NewDatabase(database.NewMemoryDBManager()), nil, nil)
	require.NoError(t, err)
	s.AddBalance(eip8246Other, big.NewInt(1))
	s.Finalise(true, true)
	s.AddBalance(eip8246Addr, big.NewInt(balance))
	return s
}

// eip8246RequireBalanceOnly checks every field of the account that EIP-8246 leaves behind.
func eip8246RequireBalanceOnly(t *testing.T, s *StateDB, balance int64) {
	require.True(t, s.Exist(eip8246Addr))
	require.Equal(t, big.NewInt(balance), s.GetBalance(eip8246Addr))
	require.Zero(t, s.GetNonce(eip8246Addr))
	require.Zero(t, s.GetCodeSize(eip8246Addr))
	require.Empty(t, s.GetCode(eip8246Addr))
	require.Equal(t, types.EmptyCodeHash, s.GetCodeHash(eip8246Addr))
	require.Equal(t, common.Hash{}, s.GetState(eip8246Addr, eip8246Slot))
	require.Equal(t, types.EmptyRootHash, s.GetStorageRoot(eip8246Addr))
	require.False(t, s.HasSelfDestructed(eip8246Addr))
	require.False(t, s.IsContractAccount(eip8246Addr))
	require.False(t, s.IsContractAvailable(eip8246Addr))

	// Kaia: an externally owned account whose key is the one derived from the address.
	acc := s.GetAccount(eip8246Addr)
	require.Equal(t, account.ExternallyOwnedAccountType, acc.Type())
	require.False(t, acc.GetHumanReadable())
	require.True(t, accountkey.NewAccountKeyLegacy().Equal(s.GetKey(eip8246Addr)))
}

func TestEIP8246_KeepsBalance(t *testing.T) {
	for _, commitOnly := range []bool{false, true} {
		s := eip8246Contract(t, 5)
		s.SelfDestruct8246(eip8246Addr)

		// Within the transaction the contract is marked, and nothing else has changed.
		require.True(t, s.HasSelfDestructed(eip8246Addr))
		require.Equal(t, big.NewInt(5), s.GetBalance(eip8246Addr))
		require.Equal(t, uint64(2), s.GetNonce(eip8246Addr))
		require.Equal(t, 2, s.GetCodeSize(eip8246Addr))
		require.Equal(t, common.HexToHash("0x2a"), s.GetState(eip8246Addr, eip8246Slot))

		// Value that arrives after the mark is kept as well.
		s.AddBalance(eip8246Addr, big.NewInt(3))

		// The state tests commit a transaction without Finalise.
		if !commitOnly {
			s.Finalise(true, true)
			eip8246RequireBalanceOnly(t, s, 8)
		}
		root, err := s.Commit(true)
		require.NoError(t, err)
		eip8246RequireBalanceOnly(t, s, 8)

		// The state is the one in which the address was only ever funded.
		funded := eip8246Funded(t, 8)
		fundedRoot, err := funded.Commit(true)
		require.NoError(t, err)
		require.Equal(t, fundedRoot, root, "commitOnly=%v", commitOnly)

		// And it is still that after a reload from the database.
		reloaded, err := New(root, s.Database(), nil, nil)
		require.NoError(t, err)
		eip8246RequireBalanceOnly(t, reloaded, 8)
	}
}

func TestEIP8246_ZeroBalanceIsDeleted(t *testing.T) {
	for _, commitOnly := range []bool{false, true} {
		s := eip8246Contract(t, 5)
		s.SelfDestruct8246(eip8246Addr)
		s.SubBalance(eip8246Addr, big.NewInt(5))
		if !commitOnly {
			s.Finalise(true, true)
			require.False(t, s.Exist(eip8246Addr))
		}
		root, err := s.Commit(true)
		require.NoError(t, err)
		require.False(t, s.Exist(eip8246Addr))

		// The state is the one in which the address was never used.
		unused := eip8246Funded(t, 0)
		unusedRoot, err := unused.Commit(true)
		require.NoError(t, err)
		require.Equal(t, unusedRoot, root, "commitOnly=%v", commitOnly)
	}

	// It is deleted because it self-destructed, not because it is empty: also a caller
	// that keeps empty accounts does not keep it.
	s := eip8246Contract(t, 0)
	s.SelfDestruct8246(eip8246Addr)
	s.Finalise(false, true)
	require.False(t, s.Exist(eip8246Addr))
}

// SelfDestruct6780 still burns: the fork rules of the caller decide which function runs.
func TestEIP8246_SelfDestruct6780StillBurns(t *testing.T) {
	s := eip8246Contract(t, 5)
	s.SelfDestruct6780(eip8246Addr)
	require.Zero(t, s.GetBalance(eip8246Addr).Sign())
	s.AddBalance(eip8246Addr, big.NewInt(3))
	s.Finalise(true, true)
	require.False(t, s.Exist(eip8246Addr))
	require.Zero(t, s.GetBalance(eip8246Addr).Sign())
}

// A contract that was not created in the current transaction is not marked (EIP-6780).
func TestEIP8246_OnlyNewContracts(t *testing.T) {
	s := eip8246Contract(t, 5)
	s.Finalise(true, true) // the transaction that created the contract ends here

	s.SelfDestruct8246(eip8246Addr)
	require.False(t, s.HasSelfDestructed(eip8246Addr))
	s.Finalise(true, true)

	require.Equal(t, big.NewInt(5), s.GetBalance(eip8246Addr))
	require.Equal(t, uint64(2), s.GetNonce(eip8246Addr))
	require.Equal(t, 2, s.GetCodeSize(eip8246Addr))
	require.Equal(t, common.HexToHash("0x2a"), s.GetState(eip8246Addr, eip8246Slot))
	require.Equal(t, account.SmartContractAccountType, s.GetAccount(eip8246Addr).Type())

	// Neither is an address without an account.
	s.SelfDestruct8246(common.HexToAddress("0x8246000000000000000000000000000000000003"))
	s.Finalise(true, true)
}

func TestEIP8246_Revert(t *testing.T) {
	// The mark is reverted: the contract stays a contract.
	s := eip8246Contract(t, 5)
	id := s.Snapshot()
	s.SelfDestruct8246(eip8246Addr)
	s.AddBalance(eip8246Addr, big.NewInt(3))
	s.RevertToSnapshot(id)
	require.False(t, s.HasSelfDestructed(eip8246Addr))
	s.Finalise(true, true)
	require.Equal(t, big.NewInt(5), s.GetBalance(eip8246Addr))
	require.Equal(t, uint64(2), s.GetNonce(eip8246Addr))
	require.Equal(t, 2, s.GetCodeSize(eip8246Addr))
	require.Equal(t, account.SmartContractAccountType, s.GetAccount(eip8246Addr).Type())

	// A second mark is reverted: the first one still holds.
	s = eip8246Contract(t, 5)
	s.SelfDestruct8246(eip8246Addr)
	id = s.Snapshot()
	s.SelfDestruct8246(eip8246Addr)
	s.AddBalance(eip8246Addr, big.NewInt(3))
	s.RevertToSnapshot(id)
	require.True(t, s.HasSelfDestructed(eip8246Addr))
	s.Finalise(true, true)
	eip8246RequireBalanceOnly(t, s, 5)

	// The creation itself is reverted: there is no account.
	s, err := New(common.Hash{}, NewDatabase(database.NewMemoryDBManager()), nil, nil)
	require.NoError(t, err)
	id = s.Snapshot()
	s.CreateSmartContractAccount(eip8246Addr, params.CodeFormatEVM, eip8246Rules)
	s.AddBalance(eip8246Addr, big.NewInt(5))
	s.SelfDestruct8246(eip8246Addr)
	s.RevertToSnapshot(id)
	s.Finalise(true, true)
	require.False(t, s.Exist(eip8246Addr))
}

// A copy of the state in the middle of a transaction carries the mark.
func TestEIP8246_Copy(t *testing.T) {
	s := eip8246Contract(t, 5)
	s.SelfDestruct8246(eip8246Addr)
	cpy := s.Copy()
	// A copy has no journal, so Commit is what finalises it.
	_, err := cpy.Commit(true)
	require.NoError(t, err)
	eip8246RequireBalanceOnly(t, cpy, 5)
}

// The address can hold a contract again, and the contract gets the balance.
func TestEIP8246_Recreate(t *testing.T) {
	s := eip8246Contract(t, 5)
	s.SelfDestruct8246(eip8246Addr)
	s.Finalise(true, true)
	eip8246RequireBalanceOnly(t, s, 5)

	// What EVM.create does: the new account takes over the balance.
	s.CreateSmartContractAccount(eip8246Addr, params.CodeFormatEVM, eip8246Rules)
	s.SetNonce(eip8246Addr, 1)
	require.NoError(t, s.SetCode(eip8246Addr, []byte{0x00}))
	s.Finalise(true, true)
	require.Equal(t, big.NewInt(5), s.GetBalance(eip8246Addr))
	require.Equal(t, uint64(1), s.GetNonce(eip8246Addr))
	require.Equal(t, account.SmartContractAccountType, s.GetAccount(eip8246Addr).Type())
	require.Equal(t, common.Hash{}, s.GetState(eip8246Addr, eip8246Slot))
}
