package notify

import (
	"net/url"
	"sort"
	"strings"
)

// secretMasker returns a function that replaces every value substituted
// from the environment, raw or URL query/path-escaped, with its ${NAME}
// reference. Values shorter than four bytes are left alone so common
// substrings aren't masked.
func secretMasker(env map[string]string) func(string) string {
	type pair struct{ old, ref string }
	var pairs []pair
	for name, v := range env {
		if len(v) < 4 {
			continue
		}
		for _, form := range []string{v, url.QueryEscape(v), url.PathEscape(v)} {
			pairs = append(pairs, pair{form, "${" + name + "}"})
		}
	}
	if len(pairs) == 0 {
		return func(s string) string { return s }
	}
	sort.Slice(pairs, func(i, j int) bool {
		if len(pairs[i].old) != len(pairs[j].old) {
			return len(pairs[i].old) > len(pairs[j].old)
		}
		return pairs[i].old < pairs[j].old || pairs[i].old == pairs[j].old && pairs[i].ref < pairs[j].ref
	})
	args := make([]string, 0, 2*len(pairs))
	for _, p := range pairs {
		args = append(args, p.old, p.ref)
	}
	return strings.NewReplacer(args...).Replace
}
