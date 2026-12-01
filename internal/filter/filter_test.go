package filter

import "testing"

func TestApplyFirstFolderWins(t *testing.T) {
	rules := []Rule{
		{Field: "from", Match: "is", Value: "boss@example.com", Action: "inbox"},
		{Field: "from", Match: "contains", Value: "example.com", Action: "spam"},
		{Field: "subject", Match: "contains", Value: "发票", Action: "star"},
	}
	folder, read, star := Apply(rules, "boss@example.com", "老板", "", "发票", "spam")
	if folder != "inbox" || read || !star {
		t.Fatalf("folder=%s read=%v star=%v", folder, read, star)
	}
}
