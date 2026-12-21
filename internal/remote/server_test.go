package remote

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestControl(t *testing.T) {
	key := strings.Repeat("b", 40)
	count := 0
	h := Router(key, func(ctx context.Context, a Action) (State, error) { count++; return State{Host: "demo"}, nil })
	for _, c := range []struct {
		key, p string
		code   int
	}{{"", "{}", 401}, {"chat", "{}", 401}, {key, "{\"Action\":\"shell\"}", 400}, {key, "{\"Action\":\"load\",\"cmd\":1}", 400}, {key, "{\"Action\":\"status\"}", 200}} {
		r := httptest.NewRequest("POST", "/control/v1", strings.NewReader(c.p))
		r.Header.Set("Authorization", "Bearer "+c.key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.code {
			t.Fatal(w.Code)
		}
	}
	if count != 1 {
		t.Fatal(count)
	}
}
