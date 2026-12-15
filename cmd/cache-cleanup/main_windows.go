//go:build windows && amd64

package main

import (
	"os"

	"native-launcher/internal/cacheauth"
)

func main() {
	if len(os.Args) != 1 {
		os.Exit(int(cacheauth.InvalidInvocation))
	}
	os.Exit(int(cacheauth.ServeInstalled()))
}
