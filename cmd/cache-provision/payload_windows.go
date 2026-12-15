//go:build cache_provision_payload

package main

import _ "embed"

//go:embed CacheDeployV2.exe
var component []byte
