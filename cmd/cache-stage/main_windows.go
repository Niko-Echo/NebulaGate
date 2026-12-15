package main

import (
	"os"

	"native-launcher/internal/cacheauth"
)

func main() {
	var err error
	switch {
	case len(os.Args) == 1:
		err = cacheauth.Stage(component)
	case len(os.Args) == 2 && os.Args[1] == "install-manual":
		err = cacheauth.StageManual(manual)
	case len(os.Args) == 2 && os.Args[1] == "install-product":
		err = cacheauth.StageProduct(manual, provision)
	default:
		os.Exit(2)
	}
	if err != nil {
		os.Exit(1)
	}
}
