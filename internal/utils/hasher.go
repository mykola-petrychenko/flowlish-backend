package utils

import (
	"encoding/base64"
	"hash/fnv"
)

// GenerateHash returns a fast, deterministic, non-cryptographic hash of data, suitable for stable IDs.
func GenerateHash(data string) string {
	h := fnv.New64a()
	h.Write([]byte(data))
	sum := h.Sum(nil)
	return base64.RawURLEncoding.EncodeToString(sum)
}
