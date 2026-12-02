// Modifications Copyright 2024 The Kaia Authors
// Modifications Copyright 2018 The klaytn Authors
// Copyright 2014 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.
//
// This file is derived from core/vm/common.go (2018/06/04).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package vm

import (
	"fmt"

	"github.com/holiman/uint256"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/math"
	"github.com/kaiachain/kaia/params"
)

// CheckMaxInitCodeSize checks the size of contract initcode against the protocol-defined limit.
// The limit is 49152 bytes since Shanghai (EIP-3860) and 131072 bytes since Amsterdam (EIP-7954).
func CheckMaxInitCodeSize(rules *params.Rules, size uint64) error {
	if rules.IsAmsterdam {
		if size > params.MaxInitCodeSizeAmsterdam {
			return fmt.Errorf("%w: code size %v limit %v", ErrMaxInitCodeSizeExceeded, size, params.MaxInitCodeSizeAmsterdam)
		}
	} else if rules.IsShanghai {
		if size > params.MaxInitCodeSize {
			return fmt.Errorf("%w: code size %v limit %v", ErrMaxInitCodeSizeExceeded, size, params.MaxInitCodeSize)
		}
	}
	return nil
}

// CheckMaxCodeSize checks the size of contract code against the protocol-defined limit.
// The limit is 24576 bytes (EIP-170, active from genesis in Kaia) and 65536 bytes since
// Amsterdam (EIP-7954).
//
// Unlike go-ethereum, the error is returned unwrapped. The receipt status is consensus data
// in Kaia and it is looked up by error identity (blockchain.getReceiptStatusFromErrTxFailed),
// so a wrapped error would turn ReceiptStatuserrMaxCodeSizeExceed (0x06) into
// ReceiptStatusErrDefault (0x02).
func CheckMaxCodeSize(rules *params.Rules, size uint64) error {
	if rules.IsAmsterdam {
		if size > params.MaxCodeSizeAmsterdam {
			return ErrMaxCodeSizeExceeded
		}
	} else if size > params.MaxCodeSize {
		return ErrMaxCodeSizeExceeded
	}
	return nil
}

// calcMemSize64 calculates the required memory size, and returns
// the size and whether the result overflowed uint64
func calcMemSize64(off, l *uint256.Int) (uint64, bool) {
	if !l.IsUint64() {
		return 0, true
	}
	return calcMemSize64WithUint(off, l.Uint64())
}

// calcMemSize64WithUint calculates the required memory size, and returns
// the size and whether the result overflowed uint64
// Identical to calcMemSize64, but length is a uint64
func calcMemSize64WithUint(off *uint256.Int, length64 uint64) (uint64, bool) {
	// if length is zero, memsize is always zero, regardless of offset
	if length64 == 0 {
		return 0, false
	}
	// Check that offset doesn't overflow
	offset64, overflow := off.Uint64WithOverflow()
	if overflow {
		return 0, true
	}
	val := offset64 + length64
	// if value < either of it's parts, then it overflowed
	return val, val < offset64
}

// getData returns a slice from the data based on the start and size and pads
// up to size with zero's. This function is overflow safe.
func getData(data []byte, start uint64, size uint64) []byte {
	length := uint64(len(data))
	if start > length {
		start = length
	}
	end := min(start+size, length)
	return common.RightPadBytes(data[start:end], int(size))
}

// toWordSize returns the ceiled word size required for memory expansion.
func toWordSize(size uint64) uint64 {
	if size > math.MaxUint64-31 {
		return math.MaxUint64/32 + 1
	}

	return (size + 31) / 32
}
