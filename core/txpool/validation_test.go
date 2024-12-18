// Copyright 2025 The go-ethereum Authors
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

package txpool

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"errors"
	"math"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/crypto/kzg4844"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

// gnosisTestConfig returns a chain config with Cancun enabled and Gnosis blob parameters.
func gnosisTestConfig() *params.ChainConfig {
	return &params.ChainConfig{
		ChainID:                 big.NewInt(100),
		HomesteadBlock:          big.NewInt(0),
		EIP150Block:             big.NewInt(0),
		EIP155Block:             big.NewInt(0),
		EIP158Block:             big.NewInt(0),
		ByzantiumBlock:          big.NewInt(0),
		ConstantinopleBlock:     big.NewInt(0),
		PetersburgBlock:         big.NewInt(0),
		IstanbulBlock:           big.NewInt(0),
		BerlinBlock:             big.NewInt(0),
		LondonBlock:             big.NewInt(0),
		ShanghaiTime:            newUint64(0),
		CancunTime:              newUint64(0),
		TerminalTotalDifficulty: big.NewInt(0),
		BlobScheduleConfig:      params.GnosisChainConfig.BlobScheduleConfig,
		MinBlobGasPrice:         newUint64(params.GnosisBlobTxMinBlobGasprice),
		MaxBlobsPerTransaction:  newInt(params.GnosisBlobTxMaxBlobs),
	}
}

func newUint64(n uint64) *uint64 { return &n }
func newInt(n int) *int          { return &n }

func TestValidateTransactionEIP2681(t *testing.T) {
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}

	head := &types.Header{
		Number:     big.NewInt(1),
		GasLimit:   5000000,
		Time:       1,
		Difficulty: big.NewInt(1),
	}

	signer := types.LatestSigner(params.TestChainConfig)

	// Create validation options
	opts := &ValidationOptions{
		Config:       params.TestChainConfig,
		Accept:       0xFF, // Accept all transaction types
		MaxSize:      32 * 1024,
		MaxBlobCount: 6,
		MinTip:       big.NewInt(0),
	}

	tests := []struct {
		name    string
		nonce   uint64
		wantErr error
	}{
		{
			name:    "normal nonce",
			nonce:   42,
			wantErr: nil,
		},
		{
			name:    "max allowed nonce (2^64-2)",
			nonce:   math.MaxUint64 - 1,
			wantErr: nil,
		},
		{
			name:    "EIP-2681 nonce overflow (2^64-1)",
			nonce:   math.MaxUint64,
			wantErr: core.ErrNonceMax,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tx := createTestTransaction(key, tt.nonce)
			err := ValidateTransaction(tx, head, signer, opts)

			if tt.wantErr == nil {
				if err != nil {
					t.Errorf("ValidateTransaction() error = %v, wantErr nil", err)
				}
			} else {
				if err == nil {
					t.Errorf("ValidateTransaction() error = nil, wantErr %v", tt.wantErr)
				} else if !errors.Is(err, tt.wantErr) {
					t.Errorf("ValidateTransaction() error = %v, wantErr %v", err, tt.wantErr)
				}
			}
		})
	}
}

// TestValidateTransactionBlobless tests that a blob transaction without any blob
// versioned hashes is rejected. The execution spec requires such a transaction to
// be invalid (NoBlobDataError) and the block validity path agrees with it
// (core.ErrMissingBlobHashes), but the stateless pool check used to accept it,
// because all the sidecar consistency checks passed vacuously.
func TestValidateTransactionBlobless(t *testing.T) {
	var blob kzg4844.Blob

	commitment, err := kzg4844.BlobToCommitment(&blob)
	if err != nil {
		t.Fatalf("failed to compute commitment: %v", err)
	}
	vhash := kzg4844.CalcBlobHashV1(sha256.New(), &commitment)
	proofs, err := kzg4844.ComputeCellProofs(&blob)
	if err != nil {
		t.Fatalf("failed to compute cell proofs: %v", err)
	}
	tests := []struct {
		name    string
		hashes  []common.Hash
		sidecar *types.BlobTxSidecar
		wantErr bool
	}{
		{
			// A blob transaction must carry at least one blob hash.
			name:    "no blob hashes",
			sidecar: &types.BlobTxSidecar{Version: types.BlobSidecarVersion1},
			wantErr: true,
		},
		{
			// Sanity check that a well-formed transaction is still accepted.
			name:   "single blob",
			hashes: []common.Hash{vhash},
			sidecar: &types.BlobTxSidecar{
				Version:     types.BlobSidecarVersion1,
				Blobs:       []kzg4844.Blob{blob},
				Commitments: []kzg4844.Commitment{commitment},
				Proofs:      proofs,
			},
		},
		{
			// Blobs are not relayed on eth/72, only cells are, so a transaction
			// without blob data but with a matching commitment and the full proof
			// set must remain acceptable.
			name:   "single blob without blob data",
			hashes: []common.Hash{vhash},
			sidecar: &types.BlobTxSidecar{
				Version:     types.BlobSidecarVersion1,
				Commitments: []kzg4844.Commitment{commitment},
				Proofs:      proofs,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tx := types.NewTx(&types.BlobTx{
				ChainID:    uint256.MustFromBig(params.MergedTestChainConfig.ChainID),
				GasTipCap:  uint256.NewInt(1),
				GasFeeCap:  uint256.NewInt(1),
				Gas:        21000,
				To:         common.Address{0x01},
				Value:      uint256.NewInt(0),
				BlobFeeCap: uint256.NewInt(params.DefaultBlobTxMinBlobGasprice),
				BlobHashes: tt.hashes,
			})
			key, err := crypto.GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			signer := types.LatestSigner(params.MergedTestChainConfig)
			tx, err = types.SignTx(tx.WithBlobTxSidecar(tt.sidecar), signer, key)
			if err != nil {
				t.Fatalf("failed to sign transaction: %v", err)
			}
			head := &types.Header{
				Number:     big.NewInt(1),
				GasLimit:   30_000_000,
				Time:       100_000_000, // all forks up to Osaka active
				Difficulty: big.NewInt(0),
			}
			opts := &ValidationOptions{
				Config:       params.MergedTestChainConfig,
				Accept:       0xff,
				MaxSize:      10 * 1024 * 1024,
				MaxBlobCount: params.DefaultBlobTxMaxBlobs,
				MinTip:       big.NewInt(0),
			}
			err = ValidateTransaction(tx, head, signer, opts)
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("unexpected validation error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected validation error, got nil")
			}
			if !strings.Contains(err.Error(), "blobless blob transaction") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestValidateBlobTxGnosisParams(t *testing.T) {
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	gnosisConfig := gnosisTestConfig()
	head := &types.Header{
		Number:     big.NewInt(1),
		GasLimit:   30000000,
		Time:       1,
		Difficulty: big.NewInt(0),
	}
	signer := types.LatestSigner(gnosisConfig)

	tests := []struct {
		name       string
		blobCount  int
		blobFeeCap uint64
		wantErr    string
	}{
		{
			name:       "gnosis: 2 blobs with sufficient fee accepted",
			blobCount:  2,
			blobFeeCap: 1000000000,
			wantErr:    "",
		},
		{
			name:       "gnosis: 3 blobs rejected",
			blobCount:  3,
			blobFeeCap: 1000000000,
			wantErr:    "transaction blob limit exceeded: blob count 3, limit 2",
		},
		{
			name:       "gnosis: fee cap below minimum rejected",
			blobCount:  1,
			blobFeeCap: 999999999,
			wantErr:    "blob fee cap",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tx := createBlobTx(key, gnosisConfig, tt.blobCount, tt.blobFeeCap)
			opts := &ValidationOptions{
				Config:       gnosisConfig,
				Accept:       1 << types.BlobTxType,
				MaxSize:      1024 * 1024,
				MaxBlobCount: *gnosisConfig.MaxBlobsPerTransaction,
				MinTip:       big.NewInt(0),
			}
			err := ValidateTransaction(tx, head, signer, opts)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			} else {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error %q does not contain %q", err.Error(), tt.wantErr)
				}
			}
		})
	}
}

// createBlobTx creates a blob transaction with the given number of blobs and fee cap.
func createBlobTx(key *ecdsa.PrivateKey, config *params.ChainConfig, blobCount int, blobFeeCap uint64) *types.Transaction {
	var (
		blobs       []kzg4844.Blob
		commitments []kzg4844.Commitment
		proofs      []kzg4844.Proof
		hashes      []common.Hash
	)
	for i := 0; i < blobCount; i++ {
		var blob kzg4844.Blob
		blob[0] = byte(i + 1) // non-zero so each blob is unique
		commit, _ := kzg4844.BlobToCommitment(&blob)
		cellProofs, _ := kzg4844.ComputeCellProofs(&blob)
		blobs = append(blobs, blob)
		commitments = append(commitments, commit)
		proofs = append(proofs, cellProofs...)
		hashes = append(hashes, kzg4844.CalcBlobHashV1(sha256.New(), &commit))
	}
	sidecar := types.NewBlobTxSidecar(types.BlobSidecarVersion1, blobs, commitments, proofs)
	blobtx := &types.BlobTx{
		ChainID:    uint256.MustFromBig(config.ChainID),
		Nonce:      0,
		GasTipCap:  uint256.NewInt(1),
		GasFeeCap:  uint256.NewInt(1000000000),
		Gas:        21000,
		BlobFeeCap: uint256.NewInt(blobFeeCap),
		BlobHashes: hashes,
		Value:      uint256.NewInt(0),
		Sidecar:    sidecar,
	}
	return types.MustSignNewTx(key, types.LatestSigner(config), blobtx)
}

// createTestTransaction creates a basic transaction for testing
func createTestTransaction(key *ecdsa.PrivateKey, nonce uint64) *types.Transaction {
	to := common.HexToAddress("0x0000000000000000000000000000000000000001")

	txdata := &types.LegacyTx{
		Nonce:    nonce,
		To:       &to,
		Value:    big.NewInt(1000),
		Gas:      21000,
		GasPrice: big.NewInt(1),
		Data:     nil,
	}

	tx := types.NewTx(txdata)
	signedTx, _ := types.SignTx(tx, types.HomesteadSigner{}, key)
	return signedTx
}
