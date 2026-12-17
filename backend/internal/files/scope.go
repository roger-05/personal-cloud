package files

import (
	"context"
	"strings"
)

// A person who was given one shared folder sees the tree starting there. Everything above it (its parents' names and ids) belongs to the owner's
// private layout and is cut out of what the person receives.

// trimContents hides everything above base in a folder listing.
func trimContents(c *Contents, base string) {
	if base == "" {
		return
	}
	cut := len(c.Breadcrumbs)
	for i, b := range c.Breadcrumbs {
		if b.ID == base {
			cut = i
			break
		}
	}
	c.Breadcrumbs = append([]Crumb{}, c.Breadcrumbs[cut:]...)
	if c.Folder != nil && c.Folder.ID == base {
		f := *c.Folder
		f.ParentID = nil
		c.Folder = &f
	}
}

// basePathPrefix is the path of base's parent, which is what a grantee must not see at the front of any search result.
func (s *Service) basePathPrefix(ctx context.Context, owner, base string) (string, error) {
	crumbs, err := s.store.Breadcrumbs(ctx, owner, base)
	if err != nil {
		return "", mapError(err)
	}
	if len(crumbs) <= 1 {
		return "", nil
	}
	names := make([]string, 0, len(crumbs)-1)
	for _, c := range crumbs[:len(crumbs)-1] {
		names = append(names, c.Name)
	}
	return "/" + strings.Join(names, "/"), nil
}

// trimSearch rewrites result paths so they begin at the shared folder.
func trimSearch(items []SearchItem, base, prefix string) {
	for i := range items {
		if prefix != "" && strings.HasPrefix(items[i].Path, prefix) {
			p := items[i].Path[len(prefix):]
			if p == "" {
				p = "/"
			}
			items[i].Path = p
		}
		if items[i].ID == base {
			items[i].ParentID = nil
		}
	}
}

// TrimSearch is the handler's entry point for the above.
func (s *Service) TrimSearch(ctx context.Context, owner, base string, res *SearchResult) error {
	if base == "" {
		return nil
	}
	prefix, err := s.basePathPrefix(ctx, owner, base)
	if err != nil {
		return err
	}
	trimSearch(res.Items, base, prefix)
	return nil
}
