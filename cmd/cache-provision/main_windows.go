package main

import (
	"errors"
	"os"

	"native-launcher/internal/cacheauth"

	"golang.org/x/sys/windows"
)

func main() {
	if len(os.Args) != 3 || os.Args[1] != "deploy" {
		os.Exit(2)
	}
	err := cacheauth.ServeDeployment(os.Args[2], component)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		os.Exit(int(windows.ERROR_TIMEOUT))
	}
	if err != nil {
		os.Exit(1)
	}
}
