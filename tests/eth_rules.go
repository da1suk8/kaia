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

package tests

import (
	"bytes"
	"errors"
	"math/big"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/math"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
)

// The execution-spec-tests fixtures are filled by an Ethereum client, so the
// results they expect follow Ethereum's rules. Where Kaia computes something
// else, the state and block fixture runners replace Kaia's value with
// Ethereum's. This file holds the replacements that are computed for a
// transaction or a block, and the package-level values that are swapped for a
// whole suite:
//
//	calldata gas              ethRules.intrinsicGas
//	EXTCODEHASH gas           ethRules.patchEVM
//	base fee and gas limit    ethRules.patchEVM
//	blob base fee             ethRules.patchEVM
//	gas price                 ethRules.gasPrice
//	fee paid to the coinbase  ethRules.minerFee
//	blob schedule             ethOsakaBlobSchedule
//	blobs per transaction     overrideGlobalsForEth
//	precompile addresses      overrideGlobalsForEth
//	pre-warmed addresses      overridePrewarmedAddressesForEth
//	account encoding          ethStateRoot, ethGenesisStateRoot
//
// A new difference of one of these kinds belongs here. A runner picks it up
// where it already calls the function. A new kind of difference also needs a
// call in each runner.
//
// The replacements that stay in the runners:
//
//	fee distribution (DeferredTxFee)        StateTest.RunNoVerify, BlockTest.Run
//	KIP-71 base fee parameters              BlockTest.Run
//	blob schedule read from the fixture     BlockTest.Run
//	excess blob gas of a block              eestAdaptor.BeforeApplyMessage, ValidateHeader
//	account type of a pre-state account     MakePreState
//	storage that is not compared            BlockTest.validateStorage
//	fork definitions                        Forks

// EthBlobTxMaxBlobs is Ethereum's limit of blobs per transaction.
// Kaia's is params.BlobTxMaxBlobs.
const EthBlobTxMaxBlobs = 6

// ethOsakaBlobSchedule returns Ethereum's blob schedule at Osaka, for the
// runner that does not take the schedule from its fixtures.
func ethOsakaBlobSchedule() *params.BlobScheduleConfig {
	return &params.BlobScheduleConfig{
		Osaka: &params.BlobConfig{
			Target:         6,
			Max:            9,
			UpdateFraction: 5007716,
		},
	}
}

// ethRules computes Ethereum's values for the fork that the embedded rules
// describe.
type ethRules struct {
	params.Rules
}

// intrinsicGas returns the intrinsic gas Ethereum charges.
// From Istanbul until Prague, Kaia charges a flat 100 gas per calldata byte.
// From Prague, it charges 16 gas per non-zero byte and 4 per zero byte.
// Ethereum has charged 16 and 4 since Istanbul, so Prague's rule is applied
// from Istanbul on.
func (r ethRules) intrinsicGas(data []byte, accessList types.AccessList, authorizationList []types.SetCodeAuthorization, contractCreation bool) (uint64, error) {
	rules := r.Rules
	if rules.IsIstanbul {
		rules.IsPrague = true
	}
	return types.IntrinsicGas(data, accessList, authorizationList, contractCreation, rules)
}

// gasPrice returns the price per gas that Ethereum charges the sender.
// Kaia derives the price from its own base fee (Message.EffectiveGasPrice).
func (r ethRules) gasPrice(envGasPrice, envBaseFee, envMaxFeePerGas, envMaxPriorityFeePerGas *big.Int) (*big.Int, error) {
	// https://github.com/ethereum/go-ethereum/blob/v1.14.11/tests/state_test_util.go#L241-L249
	var baseFee *big.Int
	if r.IsLondon {
		baseFee = envBaseFee
		if baseFee == nil {
			// Retesteth uses `0x10` for genesis baseFee. Therefore, it defaults to
			// parent - 2 : 0xa as the basefee for 'this' context.
			baseFee = big.NewInt(0x0a)
		}
	}

	// https://github.com/ethereum/go-ethereum/blob/v1.14.11/tests/state_test_util.go#L402-L416
	gasPrice := envGasPrice
	if baseFee != nil {
		gasPrice = math.BigMin(new(big.Int).Add(envMaxPriorityFeePerGas, baseFee), envMaxFeePerGas)
	}

	if gasPrice == nil {
		return nil, errors.New("no gas price provided")
	}

	return gasPrice, nil
}

// minerFee returns what Ethereum pays the coinbase for a transaction: the
// effective tip times the gas used. Kaia distributes fees by its own reward
// rules, which the runners turn off.
func (r ethRules) minerFee(gasPrice, maxFeePerGas, maxPriorityFeePerGas, envBaseFee *big.Int, usedGas uint64) *big.Int {
	effectiveTip := new(big.Int).Set(gasPrice)

	// https://github.com/ethereum/go-ethereum/blob/v1.14.11/tests/state_test_util.go#L241-L249
	// https://github.com/ethereum/go-ethereum/blob/v1.14.11/core/state_transition.go#L462-L465
	if r.IsLondon {
		baseFee := new(big.Int).Set(envBaseFee)
		if baseFee == nil {
			// Retesteth uses `0x10` for genesis baseFee. Therefore, it defaults to
			// parent - 2 : 0xa as the basefee for 'this' context.
			baseFee = big.NewInt(0x0a)
		}
		effectiveTip = math.BigMin(maxPriorityFeePerGas, new(big.Int).Sub(maxFeePerGas, baseFee))
	}

	fee := new(big.Int).SetUint64(usedGas)
	return fee.Mul(fee, effectiveTip)
}

// patchEVM makes evm execute a transaction in the block the fixture describes.
// The receiver must hold the rules of evm's block.
//   - The base fee and the gas limit come from the fixture. Kaia computes the
//     base fee by KIP-71 and has no block gas limit.
//   - The blob base fee follows EIP-4844 from excessBlobGas. Kaia derives it
//     from the base fee. excessBlobGas is read only from Osaka on, the first
//     fork where Kaia has blob transactions, and must not be nil there.
//   - EXTCODEHASH is charged by EIP-2929. Kaia did the same from Kore, and has
//     charged the flat EIP-1052 gas again since Cancun.
func (r ethRules) patchEVM(evm *vm.EVM, baseFee *big.Int, gasLimit uint64, excessBlobGas *uint64) {
	evm.Context.BaseFee = baseFee
	evm.Context.GasLimit = gasLimit
	if r.IsOsaka {
		bcfg := evm.ChainConfig().LatestBlobConfig(evm.Context.BlockNumber)
		evm.Context.BlobBaseFee = bcfg.BlobBaseFeeEIP4844(*excessBlobGas)
	}
	if r.IsCancun {
		vm.ChangeGasCostForTest(&evm.Config.JumpTable)
	}
}

// ethStateRoot returns the state root Ethereum computes for statedb.
// Kaia stores an account together with its account type and key. Ethereum
// stores nonce, balance, storage root and code hash only, so every account is
// written again in that form before hashing.
func ethStateRoot(statedb *state.StateDB) (common.Hash, error) {
	return ethStateRootWithOption(statedb, true)
}

// ethGenesisStateRoot is ethStateRoot for a genesis state, where empty
// accounts are kept.
func ethGenesisStateRoot(statedb *state.StateDB) (common.Hash, error) {
	return ethStateRootWithOption(statedb, false)
}

func ethStateRootWithOption(statedb *state.StateDB, deleteEmptyObjects bool) (common.Hash, error) {
	memDb := database.NewMemoryDBManager()
	db := state.NewDatabase(memDb)
	newState, _ := state.New(common.Hash{}, db, nil, nil)

	for addr, acc := range statedb.RawDump().Accounts {
		b, ok := new(big.Int).SetString(acc.Balance, 10)
		if !ok {
			return common.Hash{}, errors.New("balance is not decimal")
		}
		newState.SetLegacyAccountForTest(
			common.HexToAddress(addr),
			acc.Nonce,
			b,
			common.HexToHash(acc.Root),
			common.HexToHash(acc.CodeHash).Bytes(),
		)
	}

	return newState.IntermediateRoot(deleteEmptyObjects), nil
}

// overrideGlobalsForEth replaces two package-level values that production code
// reads, and returns the function that restores them.
//   - common.IsPrecompiledContractAddress accepts every address up to 0x3ff.
//     The replacement accepts only the precompiles of the fork.
//   - params.BlobTxMaxBlobs is the limit of blobs per transaction: 1 on Kaia,
//     6 on Ethereum.
//
// The precompiles of the fork are Kaia's lists, so Kaia's own precompiles
// (0x3fd to 0x3ff from Istanbul) stay in them.
//
// A replacement applies to every fork of the run. Only a value that does not
// depend on the fork, or a function that takes the rules, belongs here.
// The whole test binary shares these values, so a suite that replaces them
// must not run in parallel with other tests.
func overrideGlobalsForEth() (restore func()) {
	originalIsPrecompiledContractAddress := common.IsPrecompiledContractAddress
	originalBlobTxMaxBlobs := params.BlobTxMaxBlobs

	common.IsPrecompiledContractAddress = isPrecompiledContractAddressForEthTest
	params.BlobTxMaxBlobs = EthBlobTxMaxBlobs

	return func() {
		common.IsPrecompiledContractAddress = originalIsPrecompiledContractAddress
		params.BlobTxMaxBlobs = originalBlobTxMaxBlobs
	}
}

// overridePrewarmedAddressesForEth replaces vm.ActivePrecompiles, the addresses
// that are warm when a transaction starts, and returns the function that
// restores it. From Istanbul, Kaia adds 0x0a and 0x0b to the precompiles of the
// fork, for contracts deployed before Istanbul. The replacement leaves them
// out.
// Only the block fixture suite calls it.
func overridePrewarmedAddressesForEth() (restore func()) {
	originalActivePrecompiles := vm.ActivePrecompiles
	vm.ActivePrecompiles = activePrecompilesForEthTest
	return func() {
		vm.ActivePrecompiles = originalActivePrecompiles
	}
}

// isPrecompiledContractAddressForEthTest returns true if the input address is
// one of the precompiled contract addresses of the fork.
func isPrecompiledContractAddressForEthTest(addr common.Address, rules interface{}) bool {
	r, ok := rules.(params.Rules)
	if !ok {
		panic("unexpected type of rules")
	}
	for _, pre := range activePrecompilesForEthTest(r) {
		if bytes.Equal(pre.Bytes(), addr.Bytes()) {
			return true
		}
	}
	return false
}

// activePrecompilesForEthTest returns the precompile addresses without the vmversion0
// compatibility addresses ({10}, {11}). In EEST tests, no vmversion0 contracts exist,
// so the background access list (by statedb.Prepare) should match Ethereum's behavior.
func activePrecompilesForEthTest(rules params.Rules) []common.Address {
	switch {
	case rules.IsOsaka:
		return vm.PrecompiledAddressOsaka
	case rules.IsPrague:
		return vm.PrecompiledAddressPrague
	case rules.IsCancun:
		return vm.PrecompiledAddressCancun
	case rules.IsIstanbul:
		return vm.PrecompiledAddressIstanbul
	default:
		return vm.PrecompiledAddressesByzantium
	}
}
