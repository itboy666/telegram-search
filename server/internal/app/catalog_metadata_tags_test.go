package app

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCatalogMetadataHashtags(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       []string
	}{
		{
			"channel description",
			"#筷子监听 #TG监听 #关键词监听 #关键字监听工具 #关键字监听助手 #监听助手",
			[]string{"筷子监听", "TG监听", "关键词监听", "关键字监听工具", "关键字监听助手", "监听助手"},
		},
		{
			"normalized and adjacent",
			"介绍：＃ＴＧ监听，#中文#频道；#API_2026 #api_2026 #Café #Cafe\u0301 #123",
			[]string{"TG监听", "中文", "频道", "API_2026", "Café", "123"},
		},
		{
			"false positives",
			"https://example.org/#fragment http://example.org/?#query t.me/#invite /docs/#heading www.example.org/#test https://en.wikipedia.org/wiki/Function_(mathematics)#History https://example.com/a;#fragment https://example.com/a,#fragment C#教程 foo#bar word＃word",
			nil,
		},
		{
			"punctuation and emoji",
			"（#技术） [#教程] #音乐🎵 #视频。 # _ # #️⃣",
			[]string{"技术", "教程", "音乐", "视频"},
		},
		{
			"conservative url punctuation",
			"https://example.org/#ignored，#技术 [https://example.org/#ignored](link) #频道",
			[]string{"频道"},
		},
		{
			"unambiguous url boundaries",
			"<https://example.org/#ignored>#技术 \"https://example.org/#ignored\"#频道 https://example.org/#ignored\n#教程",
			[]string{"技术", "频道", "教程"},
		},
		{
			"oversized labels are not cut",
			"#" + strings.Repeat("长", catalogMetadataHashtagLimit+1) + " #正常",
			[]string{"正常"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := catalogMetadataHashtags(tc.text)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("hashtags=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestCatalogMetadataTagsMerge(t *testing.T) {
	got := catalogMetadataTags(
		"中文群组 ＃ＴＧ监听 #标题标签",
		"#TG监听 #频道 #中文 #标题标签",
		"人工标签，ＴＧ监听\n中文, 人工标签\r\n",
	)
	want := "人工标签,ＴＧ监听,中文,标题标签,频道"
	if got != want {
		t.Fatalf("tags=%q, want %q", got, want)
	}
	if got := catalogMetadataTags("香港服务器交流群", "公开频道介绍", "人工标签"); got != "人工标签" {
		t.Fatalf("ordinary title or prose should not become manual tags: %q", got)
	}
	if got := catalogMetadataTags("", "", "Café,cafe\u0301,CAFE\u0301"); got != "Café" {
		t.Fatalf("canonical and case-insensitive duplicates retained: %q", got)
	}
}

func TestCatalogMetadataTagsLength(t *testing.T) {
	existing := strings.Repeat("人", 250)
	got := catalogMetadataTags("", "#这个标签放不下 #短 #末", existing)
	want := existing + ",短,末"
	if got != want || utf8.RuneCountInString(got) > catalogMetadataTagLimit {
		t.Fatalf("must append only whole tags within 255 characters: %q", got)
	}
	full := strings.Repeat("人", catalogMetadataTagLimit)
	if got := catalogMetadataTags("#其他", "#频道", full); got != full {
		t.Fatalf("a full manual tags column should be preserved")
	}
	if got := catalogMetadataTags("", "", strings.Repeat("人", 256)+",短"); got != "短" {
		t.Fatalf("oversized existing tag must not produce an invalid field: %q", got)
	}
}
