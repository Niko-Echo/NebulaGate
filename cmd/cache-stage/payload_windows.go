//go:build cache_stage_payload

package main

import _ "embed"

//go:embed CacheDeployV2.exe
var component []byte

//go:embed CacheManual.exe
var manual []byte

//go:embed CacheProvisionV1.exe
var provision []byte
