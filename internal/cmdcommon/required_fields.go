package cmdcommon

import (
	"strings"

	"github.com/ankitpokhrel/jira-cli/pkg/jira"
)

// HasCustomFieldValue checks if a create `--custom` map contains a value for a given field.
// The value can be provided either by the raw Jira field key (e.g. customfield_12144)
// or by a normalized field name (lowercased, spaces replaced with hyphens).
func HasCustomFieldValue(fields map[string]string, f jira.IssueTypeField) bool {
	if len(fields) == 0 {
		return false
	}
	if _, ok := fields[f.Key]; ok {
		return true
	}
	identifier := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(f.Name)), " ", "-")
	_, ok := fields[identifier]
	return ok
}

// MergeCreateMetaAndConfiguredFields returns a slice of fields usable for create payload construction.
// It prefers schema details from Jira createmeta when available, but falls back to user-configured
// custom fields from config if createmeta is missing them.
func MergeCreateMetaAndConfiguredFields(metaFields map[string]jira.IssueTypeField) []jira.IssueTypeField {
	merged := make(map[string]jira.IssueTypeField)
	for k, v := range metaFields {
		if v.Key == "" {
			v.Key = k
		}
		if v.Key == "" {
			continue
		}
		merged[v.Key] = v
	}

	if configured, err := GetConfiguredCustomFields(); err == nil {
		for _, f := range configured {
			if f.Key == "" {
				continue
			}
			if existing, ok := merged[f.Key]; ok && existing.Schema.DataType != "" {
				continue
			}
			merged[f.Key] = f
		}
	}

	out := make([]jira.IssueTypeField, 0, len(merged))
	for _, f := range merged {
		out = append(out, f)
	}
	return out
}
