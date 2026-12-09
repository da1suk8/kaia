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

package vm

import (
	"math/big"
	"reflect"
	"runtime"
	"testing"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/require"
)

func TestJumpTableCopy(t *testing.T) {
	tbl := newConstantinopleInstructionSet()
	require.Equal(t, params.SloadGasEIP150, tbl[SLOAD].constantGas)

	deepCopy := copyJumpTable(&tbl)
	deepCopy[SLOAD].constantGas = params.SloadGasEIP2200

	require.Equal(t, params.SloadGasEIP2200, deepCopy[SLOAD].constantGas)
	require.Equal(t, params.SloadGasEIP150, tbl[SLOAD].constantGas)
}

func newTestEVM(t *testing.T, config *params.ChainConfig, vmConfig *Config) *EVM {
	t.Helper()
	statedb, err := state.New(common.Hash{}, state.NewDatabase(database.NewMemoryDBManager()), nil, nil)
	require.NoError(t, err)
	blockCtx := BlockContext{
		BlockNumber: big.NewInt(1),
		Time:        big.NewInt(0),
		CanTransfer: func(StateDB, common.Address, *big.Int) bool { return true },
		Transfer:    func(StateDB, common.Address, common.Address, *big.Int, *big.Int, *params.Rules) {},
	}
	return NewEVM(blockCtx, TxContext{}, statedb, config, vmConfig)
}

// preIstanbulConfig pins the interpreter to ConstantinopleInstructionSet.
func preIstanbulConfig() *params.ChainConfig {
	config := params.TestChainConfig.Copy()
	far := big.NewInt(1000000)
	config.IstanbulCompatibleBlock = far
	config.LondonCompatibleBlock = far
	config.KoreCompatibleBlock = far
	config.ShanghaiCompatibleBlock = far
	config.CancunCompatibleBlock = far
	config.PragueCompatibleBlock = far
	config.OsakaCompatibleBlock = far
	config.PermissionlessCompatibleBlock = far
	return config
}

// ExtraEips must apply to the interpreter's own table only. EnableEIP mutates
// operations in place, so without a deep copy it rewrites the package-level table
// and every later interpreter on the same fork inherits the extra EIP.
func TestExtraEipsKeepSharedTableIntact(t *testing.T) {
	config := preIstanbulConfig()

	evm := newTestEVM(t, config, &Config{ExtraEips: []int{2200}})
	require.Equal(t, params.SloadGasEIP2200, evm.Config.JumpTable[SLOAD].constantGas, "ExtraEips was not applied")

	require.Equal(t, params.SloadGasEIP150, ConstantinopleInstructionSet[SLOAD].constantGas)

	victim := newTestEVM(t, config, &Config{})
	require.Equal(t, params.SloadGasEIP150, victim.Config.JumpTable[SLOAD].constantGas)
}

// ChangeGasCostForTest is handed evm.Config.JumpTable, which shares its operations
// with a package-level table. It runs for every Cancun-or-later fixture in the
// tests package, so the leak needs no ExtraEips at all.
func TestChangeGasCostForTestKeepsSharedTableIntact(t *testing.T) {
	config := params.TestChainConfig
	require.True(t, config.Rules(big.NewInt(1)).IsOsaka, "fixture must select OsakaInstructionSet")
	before := OsakaInstructionSet[EXTCODEHASH].constantGas
	require.NotEqual(t, params.WarmStorageReadCostEIP2929, before)

	evm := newTestEVM(t, config, &Config{})
	ChangeGasCostForTest(&evm.Config.JumpTable)

	require.Equal(t, params.WarmStorageReadCostEIP2929, evm.Config.JumpTable[EXTCODEHASH].constantGas)
	require.Equal(t, before, OsakaInstructionSet[EXTCODEHASH].constantGas)
}

// The EIP-8024 opcodes are defined only from the Amsterdam table on.
func TestEIP8024JumpTable(t *testing.T) {
	want := map[OpCode]uint64{
		DUPN:     params.DupNComputationCost,
		SWAPN:    params.SwapNComputationCost,
		EXCHANGE: params.ExchangeComputationCost,
	}
	for op, computationCost := range want {
		require.Nil(t, OsakaInstructionSet[op], op.String())
		require.Nil(t, PermissionlessInstructionSet[op], op.String())

		operation := AmsterdamInstructionSet[op]
		require.NotNil(t, operation, op.String())
		require.Equal(t, uint64(3), operation.constantGas, op.String())
		require.Nil(t, operation.dynamicGas, op.String())
		require.Equal(t, computationCost, operation.computationCost, op.String())
	}
	require.Equal(t, uint64(237), AmsterdamInstructionSet[DUPN].computationCost)
	require.Equal(t, uint64(199), AmsterdamInstructionSet[SWAPN].computationCost)
	require.Equal(t, uint64(199), AmsterdamInstructionSet[EXCHANGE].computationCost)
}

// SLOTNUM (EIP-7843) is defined only from the Amsterdam table on.
func TestEIP7843JumpTable(t *testing.T) {
	require.Equal(t, OpCode(0x4b), SLOTNUM)
	require.Equal(t, "SLOTNUM", SLOTNUM.String())
	require.Equal(t, SLOTNUM, StringToOp("SLOTNUM"))

	before := map[string]*JumpTable{
		"Constantinople": &ConstantinopleInstructionSet,
		"Istanbul":       &IstanbulInstructionSet,
		"London":         &LondonInstructionSet,
		"Kore":           &KoreInstructionSet,
		"Shanghai":       &ShanghaiInstructionSet,
		"Cancun":         &CancunInstructionSet,
		"Prague":         &PragueInstructionSet,
		"Osaka":          &OsakaInstructionSet,
		"Permissionless": &PermissionlessInstructionSet,
	}
	for name, table := range before {
		require.Nil(t, table[SLOTNUM], name)
	}

	operation := AmsterdamInstructionSet[SLOTNUM]
	require.NotNil(t, operation)
	require.Equal(t, uint64(2), operation.constantGas) // the EIP's value, as NUMBER and TIMESTAMP
	require.Nil(t, operation.dynamicGas)
	require.Nil(t, operation.memorySize)
	require.Equal(t, 0, operation.minStack)
	require.Equal(t, int(params.StackLimit)-1, operation.maxStack)
	require.Equal(t, uint64(params.SlotNumComputationCost), operation.computationCost)
	require.Equal(t, uint64(265), operation.computationCost)
	// SLOTNUM is priced like the opcodes that push one value of the block context.
	require.Equal(t, AmsterdamInstructionSet[NUMBER].constantGas, operation.constantGas)
	require.Equal(t, AmsterdamInstructionSet[TIMESTAMP].constantGas, operation.constantGas)
}

// TestEIP7708JumpTable pins which SELFDESTRUCT runs once the Amsterdam fork is on. The
// EIP-7708 log is emitted by opSelfdestruct6780 only: opSelfdestruct, which Cancun
// replaced, is not in the Amsterdam table. SELFDESTRUCT has no computation cost.
func TestEIP7708JumpTable(t *testing.T) {
	name := func(f executionFunc) string {
		return runtime.FuncForPC(reflect.ValueOf(f).Pointer()).Name()
	}
	want := name(opSelfdestruct6780)
	require.NotEqual(t, want, name(opSelfdestruct))
	require.Equal(t, want, name(AmsterdamInstructionSet[SELFDESTRUCT].execute))
	require.Equal(t, want, name(PermissionlessInstructionSet[SELFDESTRUCT].execute))
	require.Equal(t, uint64(params.SelfDestructComputationCost), AmsterdamInstructionSet[SELFDESTRUCT].computationCost)
	require.Zero(t, AmsterdamInstructionSet[SELFDESTRUCT].computationCost)
	// The opcodes that emit a log by themselves do have one.
	require.Equal(t, uint64(500), AmsterdamInstructionSet[LOG3].computationCost)
}
