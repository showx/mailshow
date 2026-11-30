package app

import "crypto/rand"

func readFull(b []byte) (int, error) {
	return rand.Read(b)
}
