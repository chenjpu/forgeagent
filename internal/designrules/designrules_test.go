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

func TestIsStartCommandExactMatchAndDefaults(t *testing.T) {
	commands := []string{" 进入设计 ", "Start-Design", "/design"}
	cases := []struct {
		body string
		want bool
	}{
		{"@opencode 进入设计", true},
		{"  @agent   START-DESIGN  \n", true},
		{"\u3000@agent\n /design \u3000", true},
		{"\u200b @agent 进入设计 \ufeff", true},
		{"@agent 没效果", false},
		{"@agent 不要进入设计", false},
		{"@agent 进入设计 extra", false},
		{"进入设计", true}, // worker separately requires the comment to address the bot
	}
	for _, tc := range cases {
		if got := IsStartCommand(tc.body, commands); got != tc.want {
			t.Errorf("IsStartCommand(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
	if !IsStartCommand("@opencode /design", nil) || !IsStartCommand("@opencode 进入设计", nil) {
		t.Fatal("built-in start commands should match when config is empty")
	}
}
