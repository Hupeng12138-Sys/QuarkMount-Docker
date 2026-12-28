package main

import (
	"crypto/sha256"
	"fmt"
)

const appVersion = "0.15.1"

// Identify the embedded page, rather than an image tag that can be reused.
func dashboardDigest() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(dashboard)))
}
