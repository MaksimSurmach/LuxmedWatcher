package viewer

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestExternalWorkerRequiresOneBoundedTicket(t *testing.T) {
	key, ticket := strings.Repeat("a", 64), strings.Repeat("b", 64)
	body := `{"ticket":"` + ticket + `"}`
	responses := map[string]string{
		"/viewer/42": body,
		"/viewer/43": body + "{}",
		"/viewer/44": body + strings.Repeat(" ", 512),
		"/viewer/45": strings.Replace(body, ticket, strings.Repeat("z", 64), 1),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || responses[r.URL.Path] == "" || r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("unexpected ticket request")
		}
		w.Write([]byte(responses[r.URL.Path]))
	}))
	defer server.Close()
	for id := 42; id <= 45; id++ {
		got, err := RequestTicket(t.Context(), server.Client(), server.URL+"/viewer/"+strconv.Itoa(id), key)
		if id == 42 {
			if err != nil || got != ticket {
				t.Fatal("valid ticket rejected")
			}
		} else if err == nil || got != "" {
			t.Error("invalid ticket accepted")
		}
	}
}
