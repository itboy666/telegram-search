package app

import "testing"

func TestTelegramPreviewResourceType(t *testing.T) {
	const profile = `<div class="tgme_page_title">收录测试资源</div>`
	const action = `<div class="tgme_page_action"><a class="tgme_action_button_new shine" href="tg://resolve?domain=examplebot">Start Bot</a></div>`
	const owner = `<div class="tgme_widget_message_owner_name">媒体频道</div>`
	post := func(content string) string {
		return `<div class="tgme_widget_message" data-post="examplebot/12">` + content + owner + `</div>`
	}
	cases := []struct {
		name, link, body, kind string
	}{
		{
			"public bot start action",
			"https://t.me/trctrxbot",
			`<div class="tgme_page_title">USDT转账监听机器人</div>
			<div class="tgme_page_extra">@TRCTRXBot</div>
			<div class="tgme_page_action"><a class="tgme_action_button_new shine" href="tg://resolve?domain=trctrxbot"><strong>Start</strong> Bot</a></div>`,
			"bot",
		},
		{
			"bot without bot suffix",
			"https://t.me/botfather",
			profile + `<div class="tgme_page_extra">@BotFather</div>
			<div class="tgme_page_action"><a class="tgme_action_button_new shine" href="tg://resolve?domain=botfather">Start Bot</a></div>`,
			"bot",
		},
		{
			"monthly user count on a second metadata line",
			"https://t.me/botfather",
			profile + `<div class="tgme_page_extra">@BotFather</div>
			<div class="tgme_page_extra">7 845 807 monthly users</div>`,
			"bot",
		},
		{
			"bot-like username is not positive evidence",
			"https://t.me/examplebot",
			profile + `<div class="tgme_page_extra">@examplebot</div>
			<div class="tgme_page_action"><a class="tgme_action_button_new" href="tg://resolve?domain=examplebot">Send Message</a></div>`,
			"other",
		},
		{
			"start action for another username does not classify link",
			"https://t.me/exampleuser",
			profile + `<div class="tgme_page_extra">@exampleuser</div>` + action,
			"other",
		},
		{
			"group evidence beats bot handle hint",
			"https://t.me/examplebot",
			profile + `<div class="tgme_page_extra">226 members, 7 online</div>
			<div class="tgme_page_action"><a class="tgme_action_button_new" href="tg://resolve?domain=examplebot">Send Message</a></div>`,
			"group",
		},
		{
			"channel evidence beats bot handle hint",
			"https://t.me/examplebot",
			profile + `<div class="tgme_page_extra">2 345 subscribers</div>
			<div class="tgme_page_action"><a class="tgme_action_button_new" href="tg://resolve?domain=examplebot">Send Message</a></div>`,
			"channel",
		},
		{
			"description is not a bot action",
			"https://t.me/exampleuser",
			profile + `<div class="tgme_page_description">Press “Start Bot” to open our support assistant.</div>
			<div class="tgme_page_action"><a class="tgme_action_button_new" href="tg://resolve?domain=exampleuser">Send Message</a></div>`,
			"other",
		},
		{
			"group invite with member count",
			"https://t.me/+TestInvite_Group",
			profile + `<div class="tgme_page_extra">23 members, 3 online</div>`,
			"group",
		},
		{
			"channel invite with subscribers",
			"https://t.me/+TestInvite_Channel",
			profile + `<div class="tgme_page_extra">654 subscribers</div>`,
			"channel",
		},
		{
			"ambiguous invite without classification evidence",
			"https://t.me/+TestInvite_Unknown",
			profile + `<div class="tgme_page_action"><a class="tgme_action_button_new" href="tg://join?invite=TestInvite_Unknown">Join</a></div>`,
			"other",
		},
		{
			"media nested under a bot-suffixed handle is still music",
			"https://t.me/examplebot/12",
			action + post(`<div class="tgme_widget_message_audio"><div class="tgme_widget_message_audio_title">钢琴曲</div></div>`),
			"audio",
		},
		{
			"video wins over audio and photo",
			"https://t.me/examplebot/12",
			post(`<div class="tgme_widget_message_audio"></div><div class="tgme_widget_message_video_player"></div><div class="tgme_widget_message_photo_wrap"></div>`),
			"video",
		},
		{
			"document attachment wins over its photo preview",
			"https://t.me/examplebot/12",
			post(`<div class="tgme_widget_message_document"><div class="tgme_widget_message_document_title">参考手册.pdf</div></div><div class="tgme_widget_message_photo_wrap"></div>`),
			"file",
		},
		{
			"only target message media affects classification",
			"https://t.me/examplebot/12",
			`<div class="tgme_widget_message" data-post="examplebot/13"><div class="tgme_widget_message_video_player"></div></div>` +
				post(`<div class="tgme_widget_message_photo_wrap"></div><div class="tgme_widget_message_text">图文教程</div>`),
			"article",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			meta, err := parseTelegramMetadata(tc.body, tc.link)
			if err != nil {
				t.Fatalf("parseTelegramMetadata: %v", err)
			}
			if got := str(meta["type"]); got != tc.kind {
				t.Errorf("resource type = %q, want %q", got, tc.kind)
			}
		})
	}
}
