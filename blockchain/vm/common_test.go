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
	"errors"
	"testing"

	"github.com/kaiachain/kaia/params"
)

// TestCheckMaxCodeSize checks the EIP-170 limit and its EIP-7954 value on both sides of the
// Amsterdam fork.
func TestCheckMaxCodeSize(t *testing.T) {
	var (
		genesis = params.Rules{}
		before  = params.Rules{IsShanghai: true}
		after   = params.Rules{IsShanghai: true, IsAmsterdam: true}
	)
	tests := []struct {
		name  string
		rules params.Rules
		size  uint64
		fail  bool
	}{
		// EIP-170 is active from genesis in Kaia, so the limit does not depend on a fork rule.
		{"genesis rules, at the limit", genesis, 24576, false},
		{"genesis rules, over the limit", genesis, 24577, true},
		{"before the fork, at the limit", before, 24576, false},
		{"before the fork, over the limit", before, 24577, true},
		{"before the fork, at the new limit", before, 65536, true},
		{"after the fork, over the old limit", after, 24577, false},
		{"after the fork, at the limit", after, 65536, false},
		{"after the fork, over the limit", after, 65537, true},
	}
	for _, tt := range tests {
		err := CheckMaxCodeSize(&tt.rules, tt.size)
		if !tt.fail {
			if err != nil {
				t.Errorf("%s: unexpected error %v", tt.name, err)
			}
			continue
		}
		// The comparison is by identity on purpose. The receipt status of a failed creation
		// is looked up with the error value as the map key, so a wrapped error would change
		// the receipt status from 0x06 to 0x02.
		if err != ErrMaxCodeSizeExceeded {
			t.Errorf("%s: have %v, want the unwrapped ErrMaxCodeSizeExceeded", tt.name, err)
		}
	}
}

// TestCheckMaxInitCodeSize checks the EIP-3860 limit and its EIP-7954 value on both sides of
// the Amsterdam fork.
func TestCheckMaxInitCodeSize(t *testing.T) {
	var (
		preShanghai = params.Rules{}
		before      = params.Rules{IsShanghai: true}
		after       = params.Rules{IsShanghai: true, IsAmsterdam: true}
	)
	tests := []struct {
		name    string
		rules   params.Rules
		size    uint64
		wantErr string
	}{
		{"before Shanghai, no limit", preShanghai, 131073, ""},
		{"before the fork, at the limit", before, 49152, ""},
		{"before the fork, over the limit", before, 49153, "max initcode size exceeded: code size 49153 limit 49152"},
		{"before the fork, at the new limit", before, 131072, "max initcode size exceeded: code size 131072 limit 49152"},
		{"after the fork, over the old limit", after, 49153, ""},
		{"after the fork, at the limit", after, 131072, ""},
		{"after the fork, over the limit", after, 131073, "max initcode size exceeded: code size 131073 limit 131072"},
	}
	for _, tt := range tests {
		err := CheckMaxInitCodeSize(&tt.rules, tt.size)
		if tt.wantErr == "" {
			if err != nil {
				t.Errorf("%s: unexpected error %v", tt.name, err)
			}
			continue
		}
		if !errors.Is(err, ErrMaxInitCodeSizeExceeded) {
			t.Errorf("%s: have %v, want an error wrapping ErrMaxInitCodeSizeExceeded", tt.name, err)
			continue
		}
		if err.Error() != tt.wantErr {
			t.Errorf("%s: have %q, want %q", tt.name, err.Error(), tt.wantErr)
		}
	}
}
