package cacheauth

import (
	"errors"
	"os"
	"strconv"
	"testing"
)

func TestServeDeploymentRejectsExpiredOrInvalidPermit(t *testing.T) {
	for _, permit := range []string{
		strconv.FormatUint(ticks(), 10),
		strconv.FormatUint(ticks()+2*uint64(approvalBudget.Milliseconds()), 10),
		`C:\Users\Public\CacheDeployV2.exe`,
	} {
		if err := ServeDeployment(permit, []byte("fixture")); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("permit %q: %v", permit, err)
		}
	}
}
