package pilot

import (
	"context"
	"github.com/jhzhfree/eac/internal/contract"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type documentSource struct {
	System, Endpoint, Network, Path, TokenFile string
	Operations                                 []string
	References                                 map[string]string
	backend                                    *Backend
}

var documentPath = regexp.MustCompile("^/[A-Za-z0-9_./-]{1,256}$")

func safeDocumentPath(p string) bool {
	return documentPath.MatchString(p) && path.Clean(p) == p && !strings.Contains(p, "..")
}

// RegisterDocuments fixes every network location at startup. Neither the user
// nor document contents can add destinations, paths or query parameters.
func (a *App) RegisterDocuments(raw string) error {
	var sources map[string]*documentSource
	if !contract.Unique([]byte(raw), false) || decode(strings.NewReader(raw), &sources) != nil || len(sources) == 0 || len(sources) > 32 {
		return invalid
	}
	for alias, d := range sources {
		if d == nil || !valid(alias, d.System) || a.rest[d.System] == nil || !safeDocumentPath(d.Path) || len(d.Operations) == 0 || len(d.Operations) > 128 || !valid(d.Operations...) || len(d.References) > 8 || d.TokenFile != "" && !filepath.IsAbs(d.TokenFile) {
			return invalid
		}
		for name, p := range d.References {
			if !contract.SiblingName(name) || !safeDocumentPath(p) {
				return invalid
			}
		}
		b, err := pinnedHTTPS(d.Endpoint, d.Network, false)
		if err != nil {
			return err
		}
		d.backend = b
	}
	a.documents = sources
	return nil
}
func (d *documentSource) get(ctx context.Context, p string) ([]byte, error) {
	req, e := http.NewRequestWithContext(ctx, "GET", d.backend.Endpoint+p, nil)
	if e != nil {
		return nil, invalid
	}
	if d.TokenFile != "" {
		token, e := tokenFile(d.TokenFile)
		if e != nil {
			return nil, e
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, e := d.backend.Execute(req)
	if e != nil {
		return nil, unavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 || resp.StatusCode == 410 {
		return nil, denied
	}
	if resp.StatusCode != 200 {
		return nil, unavailable
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, 30001))
	if e != nil {
		return nil, unavailable
	}
	if len(data) > 30000 {
		return nil, denied
	}
	return data, nil
}
func (d *documentSource) fetch(ctx context.Context, in *importRequest) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	data, e := d.get(ctx, d.Path)
	if e != nil {
		return e
	}
	in.Document = data
	in.References = map[string]string{}
	left := 90000
	for name, p := range d.References {
		v, e := d.get(ctx, p)
		if e != nil {
			return e
		}
		left -= len(v)
		if left < 0 {
			return denied
		}
		in.References[name] = string(v)
	}
	return nil
}
func (a *App) sourceFor(m Manifest) *documentSource {
	d := a.documents[m.Remote]
	if d == nil || d.System != m.System || !slices.Contains(d.Operations, m.Tool) || digest(d) != m.OriginPin {
		return nil
	}
	return d
}
func (a *App) verifyDocument(ctx context.Context, r Release) error {
	return a.compareDocument(ctx, r, map[string]documentSnapshot{})
}

type documentSnapshot struct {
	in  importRequest
	err error
}

func (a *App) compareDocument(ctx context.Context, r Release, cache map[string]documentSnapshot) error {
	d := a.sourceFor(r.Manifest)
	if d == nil {
		return a.isolate(ctx, r, nil, "sourceChanged")
	}
	snap, ok := cache[r.Remote]
	if !ok {
		snap.err = d.fetch(ctx, &snap.in)
		cache[r.Remote] = snap
	}
	in := snap.in
	if e := snap.err; e != nil {
		if e == denied {
			return a.isolate(ctx, r, nil, "documentRejected")
		}
		return e
	}
	spec, e := contract.ImportBundle(in.Document, r.Tool, in.References)
	if e != nil {
		reason := "invalidContract"
		if ids, err := contract.Operations(in.Document); err == nil && !slices.Contains(ids, r.Tool) {
			reason = "operationRemoved"
		}
		return a.isolate(ctx, r, nil, reason)
	}
	if digest(spec) != digest(r.Contract) {
		diff := changeReport{Risk: "unchanged"}
		diff.walk("", tree(r.Contract), tree(spec))
		if diff.Total > 0 {
			return a.isolate(ctx, r, spec, "contractChanged")
		}
	}
	return nil
}
func (a *App) scanDocuments(ctx context.Context, s State) {
	cache := map[string]documentSnapshot{}
	watch := map[string]bool{}
	for _, id := range s.Active {
		watch[id] = true
	}
	for _, group := range s.Canaries {
		for _, id := range group {
			watch[id] = true
		}
	}
	for id, r := range s.Releases {
		if ctx.Err() != nil {
			return
		}
		if r.Remote == "" || r.Status != "pending" && !(r.Status == "approved" && watch[id]) {
			continue
		}
		if err := a.compareDocument(ctx, r, cache); err == unavailable {
			_ = a.event(ctx, "gateway", "openapi.unavailable", id, M{"source": r.Remote})
		}
	}
}
