package hosttools

import (
	"sort"
	"strings"
)

func Query(cat *Catalog, p QueryParams) QueryResult {
	kind := strings.ToLower(strings.TrimSpace(p.Kind))
	if kind == "" {
		kind = "tools"
	}
	limit := p.Limit
	if limit == 0 {
		limit = 15
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 40 {
		limit = 40
	}
	res := QueryResult{Kind: kind}
	if cat != nil {
		res.Distro = cat.Distro
		res.IsBlackArch = cat.IsBlackArch
		res.WordlistsTruncated = cat.WordlistsTruncated
	}
	if cat == nil {
		return res
	}
	switch kind {
	case "categories":
		res.Categories = cat.Categories
		res.TotalMatches = len(cat.Categories)
		res.Returned = len(cat.Categories)
	case "capabilities":
		items := append([]CapabilityStatus(nil), cat.Capabilities...)
		if q := strings.TrimSpace(p.Query); q != "" {
			filtered := []CapabilityStatus{}
			for _, c := range items {
				if tokensMatch(q, c.Binary, c.Path, c.Capabilities) {
					filtered = append(filtered, c)
				}
			}
			if len(filtered) == 0 && len(tokens(q)) > 1 {
				type scoredCapability struct {
					item  CapabilityStatus
					score int
				}
				scored := []scoredCapability{}
				for _, c := range items {
					score := scoreCapabilityAny(c, q)
					if score > 0 {
						scored = append(scored, scoredCapability{c, score})
					}
				}
				sort.Slice(scored, func(i, j int) bool {
					if scored[i].score != scored[j].score {
						return scored[i].score > scored[j].score
					}
					return scored[i].item.Binary < scored[j].item.Binary
				})
				filtered = make([]CapabilityStatus, 0, len(scored))
				for _, m := range scored {
					filtered = append(filtered, m.item)
				}
			}
			items = filtered
		}
		res.TotalMatches = len(items)
		if len(items) > limit {
			items = items[:limit]
			res.Truncated = true
		}
		res.Capabilities = items
		res.Returned = len(items)
	case "wordlists":
		type scored struct {
			item  WordlistEntry
			score int
		}
		matches := []scored{}
		for _, w := range cat.Wordlists {
			score, ok := scoreWordlist(w, p.Query)
			if ok {
				matches = append(matches, scored{w, score})
			}
		}
		if len(matches) == 0 && len(tokens(p.Query)) > 1 {
			for _, w := range cat.Wordlists {
				if score := scoreWordlistAny(w, p.Query); score > 0 {
					matches = append(matches, scored{w, score})
				}
			}
		}
		sort.Slice(matches, func(i, j int) bool {
			if matches[i].score != matches[j].score {
				return matches[i].score > matches[j].score
			}
			return matches[i].item.Path < matches[j].item.Path
		})
		res.TotalMatches = len(matches)
		if len(matches) > limit {
			matches = matches[:limit]
			res.Truncated = true
		}
		for _, m := range matches {
			res.Wordlists = append(res.Wordlists, m.item)
		}
		res.Returned = len(res.Wordlists)
	default:
		res.Kind = "tools"
		category := normalizeCategory(p.Category)
		type scored struct {
			item  ToolEntry
			score int
		}
		matches := []scored{}
		for _, t := range cat.Tools {
			if category != "" && category != "all" && !toolHasCategory(t, category) {
				continue
			}
			score, ok := scoreTool(t, p.Query)
			if ok {
				matches = append(matches, scored{t, score})
			}
		}
		if len(matches) == 0 && len(tokens(p.Query)) > 1 {
			for _, t := range cat.Tools {
				if category != "" && category != "all" && !toolHasCategory(t, category) {
					continue
				}
				if score := scoreToolAny(t, p.Query); score > 0 {
					matches = append(matches, scored{t, score})
				}
			}
		}
		sort.Slice(matches, func(i, j int) bool {
			if matches[i].score != matches[j].score {
				return matches[i].score > matches[j].score
			}
			return matches[i].item.Package < matches[j].item.Package
		})
		res.TotalMatches = len(matches)
		if len(matches) > limit {
			matches = matches[:limit]
			res.Truncated = true
		}
		for _, m := range matches {
			res.Tools = append(res.Tools, m.item)
		}
		res.Returned = len(res.Tools)
	}
	return res
}

func normalizeCategory(c string) string {
	c = strings.ToLower(strings.TrimSpace(c))
	return strings.TrimPrefix(c, "blackarch-")
}

func toolHasCategory(t ToolEntry, want string) bool {
	for _, c := range t.Categories {
		if normalizeCategory(c) == want {
			return true
		}
	}
	return false
}

func tokens(query string) []string {
	fields := strings.Fields(strings.ReplaceAll(strings.ToLower(query), ",", " "))
	out := fields[:0]
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

func tokensMatch(query string, values ...string) bool {
	ts := tokens(query)
	if len(ts) == 0 {
		return true
	}
	hay := strings.ToLower(strings.Join(values, " "))
	for _, tok := range ts {
		if !strings.Contains(hay, tok) {
			return false
		}
	}
	return true
}

func scoreCapabilityAny(c CapabilityStatus, query string) int {
	binary := strings.ToLower(c.Binary)
	rest := strings.ToLower(c.Path + " " + c.Capabilities)
	score := 0
	for _, tok := range tokens(query) {
		switch {
		case tok == binary:
			score += 100
		case strings.Contains(binary, tok):
			score += 50
		case strings.Contains(rest, tok):
			score += 20
		}
	}
	return score
}

func scoreWordlistToken(w WordlistEntry, tok string) int {
	name := strings.ToLower(w.Name)
	category := strings.ToLower(w.Category)
	path := strings.ToLower(w.Path)
	switch {
	case name == tok:
		return 120
	case strings.HasPrefix(name, tok):
		return 70
	case strings.Contains(name, tok):
		return 40
	case strings.Contains(category, tok):
		return 25
	case strings.Contains(path, tok):
		return 10
	default:
		return 0
	}
}

func scoreWordlist(w WordlistEntry, query string) (int, bool) {
	ts := tokens(query)
	if len(ts) == 0 {
		return 1, true
	}
	score := 0
	for _, tok := range ts {
		part := scoreWordlistToken(w, tok)
		if part == 0 {
			return 0, false
		}
		score += part
	}
	return score, true
}

func scoreWordlistAny(w WordlistEntry, query string) int {
	score := 0
	for _, tok := range tokens(query) {
		score += scoreWordlistToken(w, tok)
	}
	return score
}

func scoreTool(t ToolEntry, query string) (int, bool) {
	ts := tokens(query)
	if len(ts) == 0 {
		return 1, true
	}
	pkg := strings.ToLower(t.Package)
	desc := strings.ToLower(t.Description)
	score := 0
	for _, tok := range ts {
		tokScore := 0
		if pkg == tok {
			tokScore = 100
		} else {
			for _, b := range t.Binaries {
				if strings.ToLower(b) == tok {
					tokScore = 100
					break
				}
			}
		}
		if tokScore == 0 && strings.HasPrefix(pkg, tok) {
			tokScore = 50
		}
		if tokScore == 0 {
			for _, b := range t.Binaries {
				if strings.HasPrefix(strings.ToLower(b), tok) {
					tokScore = 50
					break
				}
			}
		}
		if tokScore == 0 {
			for _, c := range t.Categories {
				if strings.Contains(strings.ToLower(c), tok) {
					tokScore = 30
					break
				}
			}
		}
		if tokScore == 0 && strings.Contains(pkg, tok) {
			tokScore = 20
		}
		if tokScore == 0 {
			for _, b := range t.Binaries {
				if strings.Contains(strings.ToLower(b), tok) {
					tokScore = 20
					break
				}
			}
		}
		if tokScore == 0 && strings.Contains(desc, tok) {
			tokScore = 10
		}
		if tokScore == 0 {
			return 0, false
		}
		score += tokScore
	}
	return score, true
}

func scoreToolAny(t ToolEntry, query string) int {
	pkg := strings.ToLower(t.Package)
	score := 0
	for _, tok := range tokens(query) {
		tokScore := 0
		if pkg == tok {
			tokScore = 100
		} else {
			for _, b := range t.Binaries {
				if strings.ToLower(b) == tok {
					tokScore = 100
					break
				}
			}
		}
		if tokScore == 0 && strings.HasPrefix(pkg, tok) {
			tokScore = 50
		}
		if tokScore == 0 {
			for _, b := range t.Binaries {
				if strings.HasPrefix(strings.ToLower(b), tok) {
					tokScore = 50
					break
				}
			}
		}
		if tokScore == 0 {
			for _, c := range t.Categories {
				if strings.Contains(strings.ToLower(c), tok) {
					tokScore = 30
					break
				}
			}
		}
		if tokScore == 0 && strings.Contains(pkg, tok) {
			tokScore = 20
		}
		if tokScore == 0 {
			for _, b := range t.Binaries {
				if strings.Contains(strings.ToLower(b), tok) {
					tokScore = 20
					break
				}
			}
		}
		score += tokScore
	}
	return score
}
