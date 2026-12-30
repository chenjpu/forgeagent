package designrules

import "testing"

func TestIsConfirmationExactMatchIgnoresCaseAndSurroundingWhitespace(t *testing.T) {
	commands := []string{"  确定，进入研发  ", "design-approved", "  LGTM  "}
	cases := []struct {
		body string
		want bool
	}{
		{"@opencode design-approved", true},
		{"  @opencode   DESIGN-APPROVED  \n", true},
		{"\t@agent\n LGTM \u3000", true},
		{"\u3000 @opencode 确定，进入研发 \u3000", true},
		{"@agent 确定，进入研发 ", true},
		{"确认，进入研发", false},
		{"@agent 确认，进入研发", false},
		{"design-approved 但需要修改", false},
		{"design-approved extra", false},
		{"\u200b @agent design-approved \ufeff", true},
	}
	for _, tc := range cases {
		if got := IsConfirmation(tc.body, commands); got != tc.want {
			t.Errorf("IsConfirmation(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}
