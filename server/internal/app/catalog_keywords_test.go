package app

import (
	"slices"
	"strings"
	"testing"
)

func matchesCatalogKeywordGroups(keyword string, terms map[string]int) bool {
	groups := catalogQuerySearchGroups(keyword)
	if len(groups) == 0 {
		return false
	}
	for _, group := range groups {
		if !slices.ContainsFunc(group, func(term string) bool { return terms[term] > 0 }) {
			return false
		}
	}
	return true
}

func TestCatalogKeywordMatching(t *testing.T) {
	for _, tc := range []struct {
		query string
		title string
		want  bool
	}{
		{"香港服务器", "Hong-Kong Cloud VPS", true},
		{"香港服务器", "新加坡 VPS", false},
		{"香港服务器", "Hong Kong music video", false},
		{"ＨＫ－ＣＤＮ", "香港內容傳遞網路", true},
		{"香港安全CDN", "HK 安全 Content Delivery Network", true},
		{"香港安全CDN", "HK CDN", false},
		{"TLS 证书", "SSL Certificate", true},
		{"Domain", "臺灣網域服務", true},
		{"ＶＰＳ", "虚拟专用服务器", true},
		{"vps", "虚擬伺服器維護與通用 server", false},
		{"serv", "server toolkit", true},
		{"hong", "Hong Kong VPS", true},
		{"flask 教學", "Flask 教程", true},
		{"流体动力", "工程流体动力分析", true},
		{"流体动力", "流体教程", false},
		{"日本猫", "Japan Video", false},
		{"日本猫", "日本猫 视频", true},
		{"看视频", "在线看视频", true},
		{"买域名", "在线买域名", true},
		{"买域名", "卖域名", false},
		{"C++教程", "Ｃ＋＋１７ 教程", true},
		{"C++教程", "C#教程", false},
		{"C#教程", "C#教程 进阶", true},
		{"C语言", "C 语言 入门", true},
		{"C语言", "Go语言 入门", false},
		{"HK", "HKC benchmark", false},
	} {
		t.Run(tc.query+"/"+tc.title, func(t *testing.T) {
			terms := catalogResourceSearchTerms(Row{"title": tc.title})
			if got := matchesCatalogKeywordGroups(tc.query, terms); got != tc.want {
				t.Fatalf("matched=%t, want %t, groups=%v terms=%v", got, tc.want, catalogQuerySearchGroups(tc.query), terms)
			}
		})
	}
}

func TestCatalogKeywordWeightsAndLimits(t *testing.T) {
	terms := catalogResourceSearchTerms(Row{
		"title":       "Hong Kong Server 收录示例",
		"description": "香港服务器 海运",
		"tags":        "服务器, 数据中心",
		"url":         "https://t.me/+NeverIndexThisInviteCode",
	})
	if terms["服务器"] != 9 || terms["server"] != 8 || terms["~server"] >= terms["服务器"] ||
		terms["~server"] <= terms["海运"] || terms["海运"] != 2 {
		t.Fatalf("field weights invalid: %v", terms)
	}
	if matchesCatalogKeywordGroups("NeverIndexThisInviteCode", terms) {
		t.Fatalf("private invite URL leaked into indexed metadata")
	}
	large := strings.Repeat(" 流体动力分析 工程 数学统计 用户帮助 环境数据 ", 1000)
	terms = catalogResourceSearchTerms(Row{"title": large, "description": large, "tags": large})
	if len(terms) == 0 || len(terms) > catalogResourceTermLimit {
		t.Fatalf("resource term count=%d", len(terms))
	}
	for term := range terms {
		if len(term) > catalogTermByteLimit {
			t.Fatalf("out-of-range term %q", term)
		}
	}
	for _, unusable := range []string{"", "１", "云", "✨", "the and", "tokaa tokab tokac tokad tokae tokaf tokag tokah tokai tokaj tokak tokal tokam"} {
		if groups := catalogQuerySearchGroups(unusable); len(groups) > 0 {
			t.Errorf("%q should fall back to literal search; groups=%v", unusable, groups)
		}
	}
	if groups := catalogQuerySearchGroups("HK 香港 Hong Kong"); len(groups) != 1 || !slices.Contains(groups[0], "~hong-kong") {
		t.Errorf("aliases should share one concept group: %v", groups)
	}
}
