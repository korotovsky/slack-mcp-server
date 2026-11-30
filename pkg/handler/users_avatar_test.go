package handler

import (
	"testing"

	"github.com/slack-go/slack"
)

func TestProfileAvatarURL(t *testing.T) {
	cases := []struct {
		name string
		in   slack.UserProfile
		want string
	}{
		{"prefers 512", slack.UserProfile{Image512: "a512", ImageOriginal: "orig", Image192: "a192"}, "a512"},
		{"falls back to original", slack.UserProfile{ImageOriginal: "orig", Image192: "a192"}, "orig"},
		{"falls back to 192", slack.UserProfile{Image192: "a192", Image72: "a72"}, "a192"},
		{"empty when no photo", slack.UserProfile{}, ""},
	}
	for _, c := range cases {
		if got := profileAvatarURL(c.in); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
