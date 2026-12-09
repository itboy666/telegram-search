package app

import "testing"

func TestGroupControlSettingsValidation(t *testing.T) {
	for _, input := range []Row{
		{"message_max_lines": -1}, {"message_max_lines": 101}, {"message_max_lines": "2.5"},
		{"block_link_buttons": 2}, {"block_repeats": "yes"}, {"cleanup_service_messages": -1},
	} {
		if _, err := validateGroupSettings(input); err == nil {
			t.Fatal("invalid moderation setting accepted", input)
		}
	}
	for _, limit := range []int{0, 3, 100} {
		got, err := validateGroupSettings(Row{"message_max_lines": limit, "block_link_buttons": true, "block_repeats": false, "cleanup_service_messages": 1})
		if err != nil || integer(got["message_max_lines"]) != int64(limit) || integer(got["block_link_buttons"]) != 1 || integer(got["block_repeats"]) != 0 || integer(got["cleanup_service_messages"]) != 1 {
			t.Fatal("valid moderation settings rejected", got, err)
		}
	}
}
