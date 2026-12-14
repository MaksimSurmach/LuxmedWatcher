package browserconfig

import "testing"

func TestBrowserRouteConfiguration(t *testing.T) {
	const one = `"123":{"api":"http://browser:8091","viewer":"http://browser:8092/vnc"}`
	const two = `"456":{"api":"http://second:8091","viewer":"http://second:8092/vnc"}`
	routes, err := dedicated("{" + one + "," + two + "}")
	if err != nil || len(routes) != 2 || routes[123].API != "http://browser:8091" {
		t.Fatalf("routes = %v, err = %v", routes, err)
	}
	for _, raw := range []string{
		"{" + one + "," + one + "}",
		`{` + one + `,"456":{"api":"http://browser:8091","viewer":"http://browser:8092/vnc"}}`,
		`{` + one + `,"456":{"api":"http://browser:9091","viewer":"http://browser:9092/vnc"}}`,
		`{"456":{"api":"http://browser:8091","viewer":"http://second:8092/vnc"}}`,
		"{" + one + "} {}",
		"{}",
	} {
		if _, err := dedicated(raw); err == nil {
			t.Errorf("invalid worker map accepted: %s", raw)
		}
	}
}

func TestSharedBrowserRoutesUseAccountScopedPaths(t *testing.T) {
	routes, err := shared("http://browser:8091", "http://browser:8092/vnc", "123, 456")
	if err != nil || len(routes) != 2 {
		t.Fatalf("routes = %v, err = %v", routes, err)
	}
	if !routes[123].Shared || routes[123].API != "http://browser:8091/accounts/123" ||
		routes[456].Viewer != "http://browser:8092/accounts/456/vnc" {
		t.Fatalf("unscoped routes: %v", routes)
	}
	for _, invalid := range []string{"", "123,123", "00123", "../123", "9007199254740992"} {
		if _, err := shared("http://browser:8091", "http://browser:8092/vnc", invalid); err == nil {
			t.Errorf("invalid shared browser account admitted: %q", invalid)
		}
	}
}

func TestHostRouting(t *testing.T) {
	t.Setenv("LUXMED_BROWSER_SHARED", "1")
	t.Setenv("LUXMED_BROWSER_API_URL", "http://worker:8091")
	t.Setenv("LUXMED_BROWSER_VIEWER_URL", "http://worker:8092/vnc")
	t.Setenv("ADMIN_TELEGRAM_IDS", "42")
	t.Setenv("LUXMED_BROWSER_ACCOUNT_IDS", "")
	t.Setenv("LUXMED_BROWSER_ROUTES", "")
	routes, err := FromEnv()
	if err != nil || len(routes) != 1 || !routes[42].Shared {
		t.Fatalf("admin fallback: %v, %v", routes, err)
	}
	t.Setenv("LUXMED_BROWSER_ROUTES", `{"42":{"api":"http://worker:8091","viewer":"http://worker:8092/vnc"}}`)
	if _, err := FromEnv(); err == nil {
		t.Fatal("accepted conflicting worker modes")
	}
}
