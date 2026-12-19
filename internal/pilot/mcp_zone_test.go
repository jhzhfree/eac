package pilot

import (
	"github.com/jhzhfree/eac/internal/iam"
	"os"
	"strings"
	"testing"
)

func TestMCPZoneRegistration(t *testing.T) {
	raw, err := os.ReadFile("../../examples/assets/federation.json")
	if err != nil {
		t.Fatal(err)
	}
	remote := strings.Replace(string(raw), `"stock": {`, `"stock":{"zone":"branch",`, 1)
	local := strings.Replace(remote, `"stock":{`, `"stock":{"token":"`+iam.ID()+`",`, 1)
	g := App{Backend: &Backend{Zone: "gateway"}}
	w := App{Backend: &Backend{Zone: "branch"}}
	if g.RegisterSources(local) == nil || w.RegisterSources(remote) == nil || g.RegisterSources(remote) != nil || w.RegisterSources(local) != nil {
		t.Fatal("zone credential isolation")
	}
	f := g.sources["stock"]
	if f.client != nil || f.gateway == nil || f.routeHash() != w.sources["stock"].routeHash() {
		t.Fatal("route")
	}
	if _, e := f.inspect(t.Context()); e != denied {
		t.Fatal("missing worker fallback")
	}
}
