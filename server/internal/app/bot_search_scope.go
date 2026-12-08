package app

import "slices"

const botTelegramSearchScope = "telegram_bot_v2"

func botSearchFilterAllowed(kind string) bool {
	return slices.Contains([]string{"", botSearchCommunities, botSearchPosts, "group", "channel", "video", "audio", "file", "bot"}, kind)
}

func botScopedSearchInput(input Row) Row {
	return catalogMerge(input, Row{"_bot_scope": botTelegramSearchScope})
}
