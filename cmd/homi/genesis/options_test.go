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

package genesis

import (
	"encoding/json"
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/blockchain"
	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/blockchain/types/accountkey"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/require"
)

// TestAllocateDeterministicFactory checks the genesis entry of the EIP-7997 factory the way
// a node gets it: written to genesis.json, read back, and committed as the genesis state.
func TestAllocateDeterministicFactory(t *testing.T) {
	var (
		factory = common.HexToAddress("0x4e59b44847b379578588920cA78FbF26c0B4956C")
		// keccak256 of the factory's code as stored on Kaia Mainnet and Kairos.
		codeHash = common.HexToHash("0x2fa86add0aed31f33a762c9d88e807c475bd51d0f52bd0955754b2608f7e4989")
		funded   = common.HexToAddress("0x00000000000000000000000000000000000000aa")
	)

	for _, tc := range []struct {
		name  string
		alloc blockchain.GenesisAlloc
	}{
		{"no alloc yet", nil},
		{"next to other accounts", blockchain.GenesisAlloc{funded: {Balance: big.NewInt(1)}}},
		{"over an account at the same address", blockchain.GenesisAlloc{factory: {Balance: big.NewInt(1)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := params.TestKaiaConfig("permissionless")
			genesis := &blockchain.Genesis{Config: config, Alloc: tc.alloc, BlockScore: big.NewInt(InitBlockScore)}
			others := len(tc.alloc)
			if _, ok := tc.alloc[factory]; ok {
				others--
			}
			AllocateDeterministicFactory()(genesis)
			require.Len(t, genesis.Alloc, others+1)

			// genesis.json and back, as "homi setup" and "kcn init" do.
			encoded, err := json.Marshal(genesis)
			require.NoError(t, err)
			decoded := new(blockchain.Genesis)
			require.NoError(t, json.Unmarshal(encoded, decoded))
			entry, ok := decoded.Alloc[factory]
			require.True(t, ok, "no entry at the factory address")
			require.Equal(t, uint64(1), entry.Nonce, "the EIP specifies nonce 1 for a genesis account")
			require.Equal(t, codeHash, crypto.Keccak256Hash(entry.Code))
			require.Zero(t, entry.Balance.Sign())
			require.Empty(t, entry.Storage)

			blockchain.InitDeriveSha(config)
			db := database.NewMemoryDBManager()
			block := decoded.MustCommit(db)
			st, err := state.New(block.Root(), state.NewDatabase(db), nil, nil)
			require.NoError(t, err)
			require.Equal(t, params.DeterministicFactoryCode, st.GetCode(factory))
			require.Equal(t, codeHash, st.GetCodeHash(factory))
			require.Equal(t, uint64(1), st.GetNonce(factory))
			require.Zero(t, st.GetBalance(factory).Sign())
			require.Equal(t, account.SmartContractAccountType, st.GetAccount(factory).Type())
			require.Equal(t, accountkey.AccountKeyTypeFail, st.GetKey(factory).Type())
			if others == 1 {
				require.Equal(t, uint64(1), st.GetBalance(funded).Uint64())
			}
		})
	}
}
