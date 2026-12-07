package app

import "testing"

func TestTelegramPreviewMemberCount(t *testing.T) {
	const title = `<div class="tgme_page_title">示例主页</div>`
	cases := []struct {
		name  string
		link  string
		extra string
		kind  string
		count int64
	}{
		{"non-breaking spaces and online total", "https://t.me/fixture_group", "12&nbsp;345&#8239;members, 38 online", "group", 12345},
		{"space grouped digits", "https://t.me/fixture_channel", "8&#8239;993&#8239;123 subscribers", "channel", 8993123},
		{"comma grouped digits", "https://t.me/fixture_channel", "2,345,678 subscribers", "channel", 2345678},
		{"private invite with exact count", "https://t.me/+Fixture_Invite", "1 member", "group", 1},
		{"abbreviated count does not invent an exact figure", "https://t.me/fixture_channel", "1.2 K subscribers", "channel", 0},
		{"overflow does not invent an exact figure", "https://t.me/fixture_channel", "9223372036854775808 subscribers", "channel", 0},
		{"invalid thousands grouping", "https://t.me/fixture_channel", "2,34 subscribers", "channel", 0},
		{"bot usage is not a member count", "https://t.me/fixture_bot", "9 M monthly users", "bot", 0},
		{"online number alone is not a member count", "https://t.me/fixture_group", "38 online", "other", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			meta, err := parseTelegramMetadata(title+`<div class="tgme_page_extra">`+tc.extra+`</div>`, tc.link)
			if err != nil {
				t.Fatal(err)
			}
			if got := str(meta["type"]); got != tc.kind {
				t.Errorf("preview type = %q, want %q", got, tc.kind)
			}
			count, present := meta["members"]
			if tc.count == 0 {
				if present {
					t.Errorf("unconfirmed member count should be absent, got %v", count)
				}
			} else if count != tc.count {
				t.Errorf("preview count = %v, want %d", count, tc.count)
			}
		})
	}
}
