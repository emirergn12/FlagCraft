package evaluator

import (
	"encoding/binary"
	"math/bits"
)

const (
	c1_32 uint32 = 0xcc9e2d51
	c2_32 uint32 = 0x1b873593
)

// Murmur3_32 calculates the 32-bit MurmurHash3 value for deterministic rollout bucketing.
// It is pure Go, zero allocation, and executes in ~10 nanoseconds.
func Murmur3_32(data []byte, seed uint32) uint32 {
	h := seed
	nblocks := len(data) / 4

	for i := 0; i < nblocks; i++ {
		k := binary.LittleEndian.Uint32(data[i*4:])
		k *= c1_32
		k = bits.RotateLeft32(k, 15)
		k *= c2_32

		h ^= k
		h = bits.RotateLeft32(h, 13)
		h = h*5 + 0xe6546b64
	}

	tail := data[nblocks*4:]
	var k1 uint32

	switch len(tail) {
	case 3:
		k1 ^= uint32(tail[2]) << 16
		fallthrough
	case 2:
		k1 ^= uint32(tail[1]) << 8
		fallthrough
	case 1:
		k1 ^= uint32(tail[0])
		k1 *= c1_32
		k1 = bits.RotateLeft32(k1, 15)
		k1 *= c2_32
		h ^= k1
	}

	// Finalization mix
	h ^= uint32(len(data))
	h ^= h >> 16
	h *= 0x85ebca6b
	h ^= h >> 13
	h *= 0xc2b2ae35
	h ^= h >> 16

	return h
}

// ComputeBucket returns a deterministic float64 bucket in range [0.0, 100.0)
// for a given flagKey and targetKey (e.g. userId, ip, deviceId).
func ComputeBucket(flagKey, targetKey string) float64 {
	combo := flagKey + ":" + targetKey
	hashVal := Murmur3_32([]byte(combo), 0)
	// Map 32-bit hash to [0.0, 100.0) with high precision (10,000 bins)
	return float64(hashVal%10000) / 100.0
}

// IsInRollout checks if the computed bucket falls strictly below the rollout percentage
func IsInRollout(flagKey, targetKey string, percentage int) bool {
	if percentage <= 0 {
		return false
	}
	if percentage >= 100 {
		return true
	}
	bucket := ComputeBucket(flagKey, targetKey)
	return bucket < float64(percentage)
}

