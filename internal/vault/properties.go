package vault

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PropertyFilter defines a single frontmatter predicate.
type PropertyFilter struct {
	Key   string `json:"key"`
	Op    string `json:"op,omitempty"` // eq (default) | neq | contains | gt | gte | lt | lte | exists | missing
	Value any    `json:"value,omitempty"`
}

// QueryPropertiesParams configures a structured frontmatter query.
type QueryPropertiesParams struct {
	Where  []PropertyFilter `json:"where,omitempty"`
	Folder string           `json:"folder,omitempty"`
	Tag    string           `json:"tag,omitempty"`
	Select []string         `json:"select,omitempty"`
	SortBy string           `json:"sort_by,omitempty"` // modified (default) | oldest | name | property:<key>
	Limit  int              `json:"limit,omitempty"`
}

// PropertyNoteMatch is one note matching a QueryProperties call.
type PropertyNoteMatch struct {
	Path       string         `json:"path"`
	Modified   string         `json:"modified"`
	Properties map[string]any `json:"properties"`
	modTime    time.Time
	sortVal    any
}

// QueryPropertiesResult is the structured result of QueryProperties.
type QueryPropertiesResult struct {
	Count        int                 `json:"count"`
	TotalMatched int                 `json:"total_matched"`
	Truncated    bool                `json:"truncated"`
	Notes        []PropertyNoteMatch `json:"notes"`
}

// QueryProperties filters notes across the vault (or a folder) by YAML
// frontmatter predicates.
func (v *Vault) QueryProperties(p QueryPropertiesParams) (QueryPropertiesResult, error) {
	if p.Limit <= 0 || p.Limit > 500 {
		p.Limit = 100
	}
	for i := range p.Where {
		if strings.TrimSpace(p.Where[i].Key) == "" {
			return QueryPropertiesResult{}, fmt.Errorf("where[%d].key is required", i)
		}
		op := strings.ToLower(strings.TrimSpace(p.Where[i].Op))
		if op == "" {
			op = "eq"
		}
		switch op {
		case "eq", "neq", "contains", "gt", "gte", "lt", "lte", "exists", "missing":
			p.Where[i].Op = op
		default:
			return QueryPropertiesResult{}, fmt.Errorf("unsupported operator %q on key %q", p.Where[i].Op, p.Where[i].Key)
		}
		if op != "exists" && op != "missing" && p.Where[i].Value == nil {
			return QueryPropertiesResult{}, fmt.Errorf("where[%d].value is required for operator %q", i, op)
		}
	}

	sortBy := strings.TrimSpace(p.SortBy)
	if sortBy == "" {
		sortBy = "modified"
	}
	var sortPropKey string
	switch {
	case sortBy == "modified" || sortBy == "oldest" || sortBy == "name":
	case strings.HasPrefix(sortBy, "property:"):
		sortPropKey = strings.TrimSpace(strings.TrimPrefix(sortBy, "property:"))
		if sortPropKey == "" {
			return QueryPropertiesResult{}, errors.New("sort_by 'property:<key>' requires a non-empty key")
		}
	default:
		return QueryPropertiesResult{}, fmt.Errorf("unsupported sort_by %q", p.SortBy)
	}

	startDir, _, err := v.guard.ResolveFolder(p.Folder)
	if err != nil {
		return QueryPropertiesResult{}, err
	}
	wantTag := strings.TrimPrefix(strings.TrimSpace(p.Tag), "#")

	matches := []PropertyNoteMatch{}
	err = v.walkMarkdown(startDir, func(absPath, relSlash string, d fs.DirEntry) error {
		rawBytes, rErr := os.ReadFile(absPath)
		if rErr != nil {
			return nil
		}
		props, body, hasFM := SplitFrontmatter(string(rawBytes))
		if wantTag != "" && !hasTag(ExtractTags(props, body), wantTag) {
			return nil
		}
		if len(p.Where) == 0 {
			if !hasFM || len(props) == 0 {
				return nil
			}
		} else {
			for _, f := range p.Where {
				if !matchPropertyFilter(props, f) {
					return nil
				}
			}
		}

		var modTime time.Time
		if info, iErr := d.Info(); iErr == nil {
			modTime = info.ModTime()
		}

		selected := projectProperties(props, p.Select)
		var sv any
		if sortPropKey != "" && props != nil {
			sv, _ = lookupProperty(props, sortPropKey)
		}
		matches = append(matches, PropertyNoteMatch{
			Path:       relSlash,
			Modified:   modTime.UTC().Format(time.RFC3339),
			Properties: selected,
			modTime:    modTime,
			sortVal:    sv,
		})
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return QueryPropertiesResult{}, err
	}

	switch {
	case sortBy == "modified":
		sort.SliceStable(matches, func(i, j int) bool {
			if !matches[i].modTime.Equal(matches[j].modTime) {
				return matches[i].modTime.After(matches[j].modTime)
			}
			return matches[i].Path < matches[j].Path
		})
	case sortBy == "oldest":
		sort.SliceStable(matches, func(i, j int) bool {
			if !matches[i].modTime.Equal(matches[j].modTime) {
				return matches[i].modTime.Before(matches[j].modTime)
			}
			return matches[i].Path < matches[j].Path
		})
	case sortBy == "name":
		sort.SliceStable(matches, func(i, j int) bool {
			return matches[i].Path < matches[j].Path
		})
	case sortPropKey != "":
		sort.SliceStable(matches, func(i, j int) bool {
			ai, bi := matches[i].sortVal, matches[j].sortVal
			if ai == nil && bi == nil {
				return matches[i].Path < matches[j].Path
			}
			if ai == nil {
				return false
			}
			if bi == nil {
				return true
			}
			if cmp, ok := compareValues(ai, bi); ok && cmp != 0 {
				return cmp < 0
			}
			return matches[i].Path < matches[j].Path
		})
	}

	total := len(matches)
	truncated := total > p.Limit
	if truncated {
		matches = matches[:p.Limit]
	}
	return QueryPropertiesResult{
		Count:        len(matches),
		TotalMatched: total,
		Truncated:    truncated,
		Notes:        matches,
	}, nil
}

func lookupProperty(props map[string]any, key string) (any, bool) {
	if props == nil {
		return nil, false
	}
	if val, ok := props[key]; ok {
		return val, true
	}
	for k, val := range props {
		if strings.EqualFold(k, key) {
			return val, true
		}
	}
	return nil, false
}

func projectProperties(props map[string]any, selectKeys []string) map[string]any {
	out := map[string]any{}
	if props == nil {
		return out
	}
	if len(selectKeys) == 0 {
		for k, v := range props {
			out[k] = normalizePropertyValue(v)
		}
		return out
	}
	for _, k := range selectKeys {
		if v, ok := lookupProperty(props, k); ok {
			out[k] = normalizePropertyValue(v)
		}
	}
	return out
}

// normalizePropertyValue turns YAML time.Time values into clean ISO strings so
// JSON output is predictable.
func normalizePropertyValue(v any) any {
	switch tv := v.(type) {
	case time.Time:
		if tv.Hour() == 0 && tv.Minute() == 0 && tv.Second() == 0 && tv.Nanosecond() == 0 {
			return tv.Format("2006-01-02")
		}
		return tv.UTC().Format(time.RFC3339)
	case []any:
		res := make([]any, len(tv))
		for i, item := range tv {
			res[i] = normalizePropertyValue(item)
		}
		return res
	case map[string]any:
		res := make(map[string]any, len(tv))
		for k, item := range tv {
			res[k] = normalizePropertyValue(item)
		}
		return res
	default:
		return v
	}
}

func matchPropertyFilter(props map[string]any, f PropertyFilter) bool {
	val, ok := lookupProperty(props, f.Key)
	switch f.Op {
	case "exists":
		return ok && val != nil
	case "missing":
		return !ok || val == nil
	case "eq":
		if !ok || val == nil {
			return false
		}
		return valuesEqual(val, f.Value)
	case "neq":
		if !ok || val == nil {
			return true
		}
		return !valuesEqual(val, f.Value)
	case "contains":
		if !ok || val == nil {
			return false
		}
		return valueContains(val, f.Value)
	case "gt", "gte", "lt", "lte":
		if !ok || val == nil {
			return false
		}
		cmp, comparable := compareValues(val, f.Value)
		if !comparable {
			return false
		}
		switch f.Op {
		case "gt":
			return cmp > 0
		case "gte":
			return cmp >= 0
		case "lt":
			return cmp < 0
		case "lte":
			return cmp <= 0
		}
	}
	return false
}

func valuesEqual(a, b any) bool {
	// If a is a slice, eq checks if b equals any element (common for tags/aliases).
	if slice, ok := toAnySlice(a); ok {
		for _, item := range slice {
			if valuesEqual(item, b) {
				return true
			}
		}
		return false
	}
	if ab, ok := a.(bool); ok {
		if bb, ok := toBool(b); ok {
			return ab == bb
		}
		return false
	}
	if an, ok := toFloat(a); ok {
		if bn, ok := toFloat(b); ok {
			return an == bn
		}
	}
	if at, ok := toTime(a); ok {
		if bt, ok := toTime(b); ok {
			return at.Equal(bt)
		}
	}
	return strings.EqualFold(stringifyScalar(a), stringifyScalar(b))
}

func valueContains(a, b any) bool {
	needle := strings.ToLower(stringifyScalar(b))
	if needle == "" {
		return false
	}
	if slice, ok := toAnySlice(a); ok {
		for _, item := range slice {
			if strings.Contains(strings.ToLower(stringifyScalar(item)), needle) {
				return true
			}
		}
		return false
	}
	return strings.Contains(strings.ToLower(stringifyScalar(a)), needle)
}

func compareValues(a, b any) (int, bool) {
	if an, ok := toFloat(a); ok {
		if bn, ok := toFloat(b); ok {
			switch {
			case an < bn:
				return -1, true
			case an > bn:
				return 1, true
			default:
				return 0, true
			}
		}
	}
	if at, ok := toTime(a); ok {
		if bt, ok := toTime(b); ok {
			switch {
			case at.Before(bt):
				return -1, true
			case at.After(bt):
				return 1, true
			default:
				return 0, true
			}
		}
	}
	as := strings.ToLower(stringifyScalar(a))
	bs := strings.ToLower(stringifyScalar(b))
	switch {
	case as < bs:
		return -1, true
	case as > bs:
		return 1, true
	default:
		return 0, true
	}
}

func toAnySlice(v any) ([]any, bool) {
	switch s := v.(type) {
	case []any:
		return s, true
	case []string:
		out := make([]any, len(s))
		for i, item := range s {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}

func toBool(v any) (bool, bool) {
	switch tv := v.(type) {
	case bool:
		return tv, true
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(tv))
		return b, err == nil
	default:
		return false, false
	}
}

func toFloat(v any) (float64, bool) {
	switch tv := v.(type) {
	case int:
		return float64(tv), true
	case int64:
		return float64(tv), true
	case float64:
		return tv, true
	case float32:
		return float64(tv), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(tv), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func toTime(v any) (time.Time, bool) {
	switch tv := v.(type) {
	case time.Time:
		return tv.UTC(), true
	case string:
		s := strings.TrimSpace(tv)
		for _, layout := range []string{time.RFC3339, "2006-01-02"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC(), true
			}
		}
		return time.Time{}, false
	default:
		return time.Time{}, false
	}
}

func stringifyScalar(v any) string {
	switch tv := v.(type) {
	case string:
		return tv
	case time.Time:
		if tv.Hour() == 0 && tv.Minute() == 0 && tv.Second() == 0 && tv.Nanosecond() == 0 {
			return tv.Format("2006-01-02")
		}
		return tv.UTC().Format(time.RFC3339)
	default:
		return fmt.Sprintf("%v", v)
	}
}
