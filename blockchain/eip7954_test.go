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
	"crypto/ecdsa"
	"fmt"
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/fork"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/require"
)

// eip7954TxKind is a transaction type whose recipient is nil. The initcode size limit of
// EIP-3860 and EIP-7954 is applied to the data of all of them.
type eip7954TxKind struct {
	name     string
	txGas    uint64 // intrinsic gas without the data
	creation bool   // false for chain data anchoring: no recipient, but no contract either
	inner    func(nonce, gasLimit uint64, data []byte) types.TxInternalData
}

// eip7954TxKinds lists the Ethereum creation transactions, the three Kaia contract-deploy
// types and one chain data anchoring type.
func eip7954TxKinds(chainID *big.Int, from, feePayer common.Address, gasPrice *big.Int) []eip7954TxKind {
	zero := new(big.Int)
	return []eip7954TxKind{
		{"legacy", params.TxGasContractCreation, true, func(nonce, gasLimit uint64, data []byte) types.TxInternalData {
			return &types.TxInternalDataLegacy{
				AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Amount: zero, Payload: data,
			}
		}},
		{"dynamic fee", params.TxGasContractCreation, true, func(nonce, gasLimit uint64, data []byte) types.TxInternalData {
			return &types.TxInternalDataEthereumDynamicFee{
				ChainID: chainID, AccountNonce: nonce, GasTipCap: gasPrice, GasFeeCap: gasPrice, GasLimit: gasLimit, Amount: zero, Payload: data,
			}
		}},
		{"smart contract deploy", params.TxGasContractCreation, true, func(nonce, gasLimit uint64, data []byte) types.TxInternalData {
			return &types.TxInternalDataSmartContractDeploy{
				AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Amount: zero, From: from, Payload: data, CodeFormat: params.CodeFormatEVM,
			}
		}},
		{"fee delegated smart contract deploy", params.TxGasContractCreation + params.TxGasFeeDelegated, true, func(nonce, gasLimit uint64, data []byte) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedSmartContractDeploy{
				AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Amount: zero, From: from, Payload: data, CodeFormat: params.CodeFormatEVM, FeePayer: feePayer,
			}
		}},
		{"fee delegated smart contract deploy with ratio", params.TxGasContractCreation + params.TxGasFeeDelegatedWithRatio, true, func(nonce, gasLimit uint64, data []byte) types.TxInternalData {
			return &types.TxInternalDataFeeDelegatedSmartContractDeployWithRatio{
				AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, Amount: zero, From: from, Payload: data, CodeFormat: params.CodeFormatEVM, FeePayer: feePayer, FeeRatio: 30,
			}
		}},
		{"chain data anchoring", params.TxChainDataAnchoringGas, false, func(nonce, gasLimit uint64, data []byte) types.TxInternalData {
			return &types.TxInternalDataChainDataAnchoring{
				AccountNonce: nonce, Price: gasPrice, GasLimit: gasLimit, From: from, Payload: data,
			}
		}},
	}
}

// sign builds and signs the transaction, also as the fee payer when the type has one.
func (k eip7954TxKind) sign(t *testing.T, signer types.Signer, key, feePayerKey *ecdsa.PrivateKey, nonce, gasLimit uint64, data []byte) *types.Transaction {
	tx := types.NewTx(k.inner(nonce, gasLimit, data))
	if tx.IsFeeDelegatedTransaction() {
		_, err := types.SignTxAsFeePayer(tx, signer, feePayerKey)
		require.NoError(t, err)
	}
	tx, err := types.SignTx(tx, signer, key)
	require.NoError(t, err)
	require.Nil(t, tx.To(), "the limit is applied to transactions without a recipient")
	return tx
}

// TestStateTransition_EIP7954 applies creation transactions of every type in the last block
// before the Amsterdam fork and in the fork block.
func TestStateTransition_EIP7954(t *testing.T) {
	const forkBlock = 50
	config := params.TestKaiaConfig("permissionless")
	config.AmsterdamCompatibleBlock = big.NewInt(forkBlock)
	fork.SetHardForkBlockNumberConfig(config)
	t.Cleanup(func() { fork.SetHardForkBlockNumberConfig(params.TestChainConfig) })

	var (
		key, _         = crypto.HexToECDSA("8a1f9a8f95be41cd7ccb6168179afb4504aefe388d1e14474d32c45c72ce7b7a")
		feePayerKey, _ = crypto.HexToECDSA("49a7b37aa6f6645917e7b807e9d1c00d4fa71f18343b0d4122a4d2df64dd6fee")
		sender         = crypto.PubkeyToAddress(key.PublicKey)
		feePayer       = crypto.PubkeyToAddress(feePayerKey.PublicKey)
		coinbase       = common.HexToAddress("0x000000000000000000000000000000000000c0de")
		rewardbase     = common.HexToAddress("0x000000000000000000000000000000000000beef")
		gasPrice       = big.NewInt(25 * params.Gkei)
		signer         = types.LatestSignerForChainID(config.ChainID)
		kinds          = eip7954TxKinds(config.ChainID, sender, feePayer, gasPrice)
		words          = func(n uint64) uint64 { return (n + 31) / 32 }
		memGas         = func(n uint64) uint64 { return 3*words(n) + words(n)*words(n)/512 }
		blocks         = []struct {
			name   string
			number uint64
			after  bool
		}{
			{"before the fork", forkBlock - 1, false},
			{"after the fork", forkBlock, true},
		}
	)
	const gasLimit = 20_000_000

	// apply runs one transaction of the sender's nonce 0 on a fresh state.
	apply := func(t *testing.T, kind eip7954TxKind, number uint64, data []byte) (*types.Transaction, *state.StateDB, *ExecutionResult, error) {
		statedb, _ := state.New(types.EmptyRootHash, state.NewDatabase(database.NewMemoryDBManager()), nil, nil)
		rich := new(big.Int).Mul(big.NewInt(params.KAIA), big.NewInt(1000))
		statedb.AddBalance(sender, rich)
		statedb.AddBalance(feePayer, rich)

		tx := kind.sign(t, signer, key, feePayerKey, 0, gasLimit, data)
		msg, err := tx.AsMessageWithAccountKeyPicker(signer, statedb, number)
		require.NoError(t, err)

		header := &types.Header{
			Number:     new(big.Int).SetUint64(number),
			Time:       big.NewInt(0),
			BlockScore: big.NewInt(0),
			Rewardbase: rewardbase,
		}
		evm := vm.NewEVM(NewEVMBlockContext(header, nil, &coinbase), NewEVMTxContext(msg, header, config), statedb, config, &vm.Config{})
		res, err := NewStateTransition(evm, msg).TransitionDb()
		return tx, statedb, res, err
	}

	// Deployed code (EIP-170 limit). The initcode "PUSH3 n PUSH0 RETURN" returns n zero
	// bytes as the code. A creation over the limit is a valid transaction that fails, and
	// its receipt status must stay 0x06 on both sides of the fork.
	codeTests := []struct {
		size     uint64
		okBefore bool
		okAfter  bool
	}{
		{24576, true, true},
		{24577, false, true},
		{65536, false, true},
		{65537, false, false},
	}
	for _, kind := range kinds {
		if !kind.creation {
			continue
		}
		for _, tc := range codeTests {
			for _, b := range blocks {
				t.Run(fmt.Sprintf("%s: code of %d bytes %s", kind.name, tc.size, b.name), func(t *testing.T) {
					tx, statedb, res, err := apply(t, kind, b.number, common.FromHex(fmt.Sprintf("62%06x5ff3", tc.size)))
					require.NoError(t, err)

					code := statedb.GetCode(crypto.CreateAddress(sender, 0))
					if ok := (b.after && tc.okAfter) || (!b.after && tc.okBefore); !ok {
						require.Equal(t, uint(0x06), res.VmExecutionStatus)
						require.Equal(t, types.ReceiptStatuserrMaxCodeSizeExceed, res.VmExecutionStatus)
						require.Equal(t, uint64(gasLimit), res.UsedGas, "a failed creation consumes all gas")
						require.Empty(t, code)
						return
					}
					require.Equal(t, types.ReceiptStatusSuccessful, res.VmExecutionStatus)
					require.Len(t, code, int(tc.size))
					intrinsic, err := tx.IntrinsicGas(b.number)
					require.NoError(t, err)
					// PUSH3 + PUSH0 + memory expansion + 200 gas per byte of code
					require.Equal(t, intrinsic+3+2+memGas(tc.size)+params.CreateDataGas*tc.size, res.UsedGas)
				})
			}
		}
	}

	// Initcode (EIP-3860 limit). The data is n zero bytes: as initcode it starts with STOP
	// and deploys empty code. A transaction over the limit is invalid: TransitionDb returns
	// an error instead of a result, so there is no receipt.
	initcodeTests := []struct {
		size     uint64
		okBefore bool
		okAfter  bool
	}{
		{49152, true, true},
		{49153, false, true},
		{131072, false, true},
		{131073, false, false},
	}
	for _, kind := range kinds {
		for _, tc := range initcodeTests {
			for _, b := range blocks {
				t.Run(fmt.Sprintf("%s: data of %d bytes %s", kind.name, tc.size, b.name), func(t *testing.T) {
					tx, _, res, err := apply(t, kind, b.number, make([]byte, tc.size))

					if ok := (b.after && tc.okAfter) || (!b.after && tc.okBefore); !ok {
						limit := params.MaxInitCodeSize
						if b.after {
							limit = params.MaxInitCodeSizeAmsterdam
						}
						require.ErrorIs(t, err, ErrMaxInitCodeSizeExceeded)
						require.EqualError(t, err, fmt.Sprintf("max initcode size exceeded: code size %d limit %d", tc.size, limit))
						require.Nil(t, res)
						return
					}
					require.NoError(t, err)
					require.Equal(t, types.ReceiptStatusSuccessful, res.VmExecutionStatus)

					// EIP-7954 does not change the gas: 4 gas per zero byte of data and, for a
					// creation, 2 gas per word of initcode (EIP-3860).
					wantIntrinsic := kind.txGas + params.TxDataZeroGas*tc.size
					if kind.creation {
						wantIntrinsic += params.InitCodeWordGas * words(tc.size)
					}
					intrinsic, err := tx.IntrinsicGas(b.number)
					require.NoError(t, err)
					require.Equal(t, wantIntrinsic, intrinsic)
				})
			}
		}
	}

	// The receipt status is looked up by error identity. Pin it for the error value that
	// vm.CheckMaxCodeSize returns under both rule sets.
	for _, rules := range []params.Rules{config.Rules(big.NewInt(forkBlock - 1)), config.Rules(big.NewInt(forkBlock))} {
		limit := uint64(params.MaxCodeSize)
		if rules.IsAmsterdam {
			limit = params.MaxCodeSizeAmsterdam
		}
		require.NoError(t, vm.CheckMaxCodeSize(&rules, limit))
		require.Equal(t, uint(0x06), getReceiptStatusFromErrTxFailed(vm.CheckMaxCodeSize(&rules, limit+1)))
	}
}

// TestTxPool_EIP7954 checks the initcode size limit of the pool on both sides of the fork,
// and how it meets the pool's own limit on the size of a whole transaction (MaxTxDataSize,
// 131072 bytes, the same number as the EIP-7954 initcode limit).
func TestTxPool_EIP7954(t *testing.T) {
	const gasLimit = 5_000_000
	gasPrice := big.NewInt(1)

	// The pool validates against the rules of the next block (head + 1). The head of the
	// test chain is block 0, so a fork at block 2 is not active yet and a fork at block 1 is.
	for _, fk := range []struct {
		name      string
		forkBlock int64
		after     bool
	}{
		{"before the fork", 2, false},
		{"after the fork", 1, true},
	} {
		config := params.TestKaiaConfig("permissionless")
		config.AmsterdamCompatibleBlock = big.NewInt(fk.forkBlock)
		fork.SetHardForkBlockNumberConfig(config)
		t.Cleanup(func() { fork.SetHardForkBlockNumberConfig(params.TestChainConfig) })

		pool, key := setupTxPoolWithConfig(config)
		defer pool.Stop()
		feePayerKey, _ := crypto.GenerateKey()
		var (
			sender   = crypto.PubkeyToAddress(key.PublicKey)
			feePayer = crypto.PubkeyToAddress(feePayerKey.PublicKey)
			signer   = types.LatestSignerForChainID(config.ChainID)
		)
		pool.currentState.AddBalance(feePayer, new(big.Int).SetUint64(params.KAIA))

		for _, kind := range eip7954TxKinds(config.ChainID, sender, feePayer, gasPrice) {
			if !kind.creation {
				continue
			}
			t.Run(kind.name+" "+fk.name, func(t *testing.T) {
				newTx := func(size int) *types.Transaction {
					return kind.sign(t, signer, key, feePayerKey, 0, gasLimit, make([]byte, size))
				}
				if !fk.after {
					require.NoError(t, pool.validateTx(newTx(params.MaxInitCodeSize)))
					err := pool.validateTx(newTx(params.MaxInitCodeSize + 1))
					require.ErrorIs(t, err, ErrMaxInitCodeSizeExceeded)
					require.EqualError(t, err, "max initcode size exceeded: code size 49153 limit 49152")
					return
				}

				require.NoError(t, pool.validateTx(newTx(params.MaxInitCodeSize+1)), "over the old limit")

				// A transaction is more than its initcode, so the largest initcode that passes
				// the pool is MaxTxDataSize minus the rest of the transaction (the envelope).
				// The envelope varies by a byte or two with the signature values, so walk
				// over the sizes around the boundary and compare each with its own size.
				envelope := int(newTx(params.MaxInitCodeSizeAmsterdam).SizeWithoutBlobTxSidecar()) - params.MaxInitCodeSizeAmsterdam
				largest := 0
				for size := MaxTxDataSize - envelope - 4; size <= MaxTxDataSize-envelope+4; size++ {
					tx := newTx(size)
					if tx.SizeWithoutBlobTxSidecar() <= MaxTxDataSize {
						require.NoError(t, pool.validateTx(tx), "initcode %d bytes, transaction %v", size, tx.SizeWithoutBlobTxSidecar())
						largest = size
					} else {
						require.ErrorIs(t, pool.validateTx(tx), ErrOversizedData, "initcode %d bytes, transaction %v", size, tx.SizeWithoutBlobTxSidecar())
					}
				}
				require.NotZero(t, largest)
				t.Logf("%s: envelope about %d bytes, largest initcode that passed the pool %d bytes", kind.name, envelope, largest)
				// An initcode of exactly the EIP-7954 limit passes the initcode check and
				// fails the transaction size check.
				require.ErrorIs(t, pool.validateTx(newTx(params.MaxInitCodeSizeAmsterdam)), ErrOversizedData)
				// One byte more fails the initcode check, which comes first.
				err := pool.validateTx(newTx(params.MaxInitCodeSizeAmsterdam + 1))
				require.ErrorIs(t, err, ErrMaxInitCodeSizeExceeded)
				require.EqualError(t, err, "max initcode size exceeded: code size 131073 limit 131072")
			})
		}
	}
}
