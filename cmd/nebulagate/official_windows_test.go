package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOfficialReleaseMatching(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	var rows officialPage
	payload := `[
	  {"tag_name":"v0.2.30","assets":[
	    {"name":"strata-q4-lite-0.1.79-windows-x86_64-cuda-cuda13.tar.gz","digest":"HASH","size":756392366},
	    {"name":"strata-q4-lite-0.1.79-windows-x86_64-cuda-cuda12.tar.gz","digest":"HASH","size":1292520881},
	    {"name":"strata-q4-lite-0.1.75.1-windows-x86_64-cuda-cuda13.tar.gz","digest":"HASH","size":700000000},
	    {"name":"strata-q4-lite-0.1.77-windows-x86_64-cuda-cuda13.tar.gz","size":694765674}
	  ]},
	  {"tag_name":"v0.2.32","prerelease":true,"assets":[
	    {"name":"strata-q4-lite-0.1.80-windows-x86_64-cuda-cuda13.tar.gz","digest":"HASH","size":700000000}
	  ]},
	  {"tag_name":"v0.7.3","assets":[
	    {"name":"basalt-v0.7.3-windows-x64.zip","digest":"HASH","size":81687865},
	    {"name":"basalt-v0.7.3-windows-arm64.zip","digest":"HASH","size":79877272},
	    {"name":"basalt-v0.7.2-windows-x64.zip","digest":"HASH","size":80145993}
	  ]}
	]`
	if err := json.Unmarshal([]byte(strings.ReplaceAll(payload, "HASH", digest)), &rows); err != nil {
		t.Fatal(err)
	}
	strata, _, unverified := officialSources[0].matching(rows)
	if len(strata) != 1 || strata[0].Version != "0.1.79" || strata[0].SHA256 != digest[7:] ||
		!strings.HasPrefix(strata[0].URL, strataReleases+"v0.2.30/") || unverified != 1 {
		t.Fatalf("unexpected Strata matches %+v, unverified %d", strata, unverified)
	}
	basalt, _, _ := officialSources[1].matching(rows)
	if len(basalt) != 1 || basalt[0].Version != "0.7.3" || basalt[0].Bytes != 81687865 {
		t.Fatalf("unexpected Basalt matches %+v", basalt)
	}
}
