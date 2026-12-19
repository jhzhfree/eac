package pilot

import (
	"context"
	"encoding/json"
	"github.com/jhzhfree/eac/internal/contract"
	"maps"
	"slices"
)

// Pagination binds a private upstream argument to a top-level response cursor.
type Pagination struct {
	Argument string `json:"argument"`
	Next     string `json:"next"`
	MaxPages int    `json:"maxPages"`
}

func (p Pagination) valid(f *Source) bool {
	return f.Projection != nil && f.Projection.Many && !f.Approval && valid(p.Argument, p.Next) && p.Next != f.Projection.Root && p.MaxPages >= 1 && p.MaxPages <= 8
}

func (p Pagination) hide(s *contract.Shape) bool {
	if s.Properties[p.Argument].Type != "string" || slices.Contains(s.Required, p.Argument) {
		return false
	}
	delete(s.Properties, p.Argument)
	return true
}

func (f *Source) collect(ctx context.Context, who, id string, args M, check func(context.Context) bool) ([]M, int64, error) {
	p := f.Pagination
	if p != nil {
		if _, exists := args[p.Argument]; exists || id != "" || !p.valid(f) {
			return nil, 0, invalid
		}
		args = maps.Clone(args)
	}
	seen := map[string]bool{}
	all := []M{}
	for page := 1; ; page++ {
		if ctx.Err() != nil || check != nil && !check(ctx) {
			return nil, 0, unavailable
		}
		obj, err := f.callObject(ctx, f.Tool, who, id, args)
		if err != nil {
			return nil, 0, err
		}
		rows, receipt, err := f.Projection.ProjectResponse(obj, who, f.Project, id)
		if err != nil {
			return nil, 0, denied
		}
		if p == nil {
			return rows, receipt, nil
		}
		all = append(all, rows...)
		if len(all) > 100 {
			return nil, 0, downstream
		}
		encoded, err := json.Marshal(all)
		if err != nil || len(encoded) > 20<<10 {
			return nil, 0, downstream
		}
		value := obj[p.Next]
		if value == nil || value == "" {
			return all, 0, nil
		}
		cursor, ok := value.(string)
		if !ok || len(cursor) > 512 || seen[cursor] || page >= p.MaxPages {
			return nil, 0, downstream
		}
		seen[cursor] = true
		args[p.Argument] = cursor
	}
}
