//go:build cache_payload

package main

import _ "embed"

//go:embed CacheCleanup.exe
var helperPayload []byte
