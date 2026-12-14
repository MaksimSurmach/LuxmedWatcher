package viewer

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLinkRequiresOneBoundedTicket(t *testing.T) {
	key, ticket := strings.Repeat("a", 64), strings.Repeat("b", 64)
	body := `{"ticket":"` + ticket + `"}`
	responses := map[string]string{
		"/ticket/42": body,
		"/ticket/43": body + "{}",
		"/ticket/44": body + strings.Repeat(" ", 512),
		"/ticket/45": strings.Replace(body, ticket, strings.Repeat("z", 64), 1),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || responses[r.URL.Path] == "" || r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("unexpected ticket request")
		}
		w.Write([]byte(responses[r.URL.Path]))
	}))
	defer server.Close()
	client, err := New(server.URL, "https://app.example", key)
	if err != nil {
		t.Fatal(err)
	}
	if link, err := client.Link(t.Context(), 42); err != nil || link != "https://app.example/?ticket="+ticket {
		t.Fatal("valid ticket rejected")
	}
	for _, id := range []int64{43, 44, 45} {
		if link, err := client.Link(t.Context(), id); err == nil || link != "" {
			t.Error("invalid ticket accepted")
		}
	}
}
