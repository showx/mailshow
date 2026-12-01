package filter

import "strings"

// Rule 是用户自己的分拣规则。文件夹动作以第一条命中的为准。
type Rule struct {
	Field  string `json:"field"`
	Match  string `json:"match"`
	Value  string `json:"value"`
	Action string `json:"action"`
}

// Apply 根据规则调整文件夹、已读和星标。
func Apply(rules []Rule, from, fromName, to, subject, folder string) (string, bool, bool) {
	read := false
	star := false
	folderSet := false
	for _, rule := range rules {
		if !matches(rule, from, fromName, to, subject) {
			continue
		}
		switch rule.Action {
		case "spam", "trash", "inbox":
			if !folderSet {
				folder = rule.Action
				folderSet = true
			}
		case "star":
			star = true
		case "read":
			read = true
		}
	}
	return folder, read, star
}

func matches(rule Rule, from, fromName, to, subject string) bool {
	value := strings.ToLower(strings.TrimSpace(rule.Value))
	if value == "" {
		return false
	}
	var hay string
	switch rule.Field {
	case "from":
		hay = strings.ToLower(from + " " + fromName)
	case "subject":
		hay = strings.ToLower(subject)
	case "to":
		hay = strings.ToLower(to)
	default:
		return false
	}
	switch rule.Match {
	case "is":
		return strings.TrimSpace(hay) == value || strings.EqualFold(strings.TrimSpace(from), value)
	case "contains":
		return strings.Contains(hay, value)
	default:
		return false
	}
}
