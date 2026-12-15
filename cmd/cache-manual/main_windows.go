package main

import (
	"os"

	"native-launcher/internal/cacheauth"
)

func main() {
	if len(os.Args) != 3 || os.Args[1] != "clean-once" {
		os.Exit(int(cacheauth.InvalidInvocation))
	}
	os.Exit(int(cacheauth.ServeOneTime(os.Args[2])))
}
