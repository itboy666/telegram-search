#!/usr/bin/env python3
"""Adapt pinned, licensed snapshots to the offline Chinese catalog collector.

This adapter is deliberately offline. It copies only names and public links,
uses source-declared types and builds short topic descriptions without copying
Telegram profiles, member counts or messages.
"""

import argparse
import csv
import json
import re
from pathlib import Path


TGRPG = "TGrpg / TGBox 贡献者（2026-11-15 旧版；CC BY 4.0）https://github.com/TGrpg/awesome-telegram；许可 https://creativecommons.org/licenses/by/4.0/"
ITGOYO = "Awesome Telegram（© 2025 编程吴彦祖、代码蔡徐坤；MIT）https://github.com/itgoyo/awesome-telegram/tree/2549865a7990d828b2815c1610479f0c690f157d"
CORGI = "Telegram 中文圈列表（5icorgi 和贡献者；Apache-2.0）https://github.com/5icorgi/telegram-cn-list/tree/0bbcfb029679bac33031933c1a257ed32ae16786"
RECTG = "RECTG（© 2026 Jack；Apache-2.0）https://github.com/rooktwo/rectg/tree/f6a3393389ac31977e95db8a2b4acf52807b9f9f"
LITTLEXINLE = "TelegramGroup2（© 2026 Jack Vale；Apache-2.0）https://github.com/littlexinle/TelegramGroup2/tree/daaa5e968864356183889fb86af45f1dd1fa707b"
LINK = r"https?://(?:t\.me|telegram\.me)/[A-Za-z0-9_]{4,32}"
ITGOYO_ROW = re.compile(r"^\s*\*\s+(.+?)\s*[:：]\s*\[(" + LINK + r")\]\((" + LINK + r")\)\s*$", re.I)
CORGI_ROW = re.compile(r"^(💬|📣)\s*(.+?)[:：\s]*<?(" + LINK + r")>?\s*$", re.I)
EXCLUDED = re.compile(
    r"巴哈(?:姆特)?場外|全网最低|拼车|拼車|(?:账号|帳號|賬號)(?:交易|出售|批发|批發)|"
    r"合租(?:账号|帳號)|发卡网|發卡網|代充|代注册|代註冊|裸|"
    r"网盘[群资源]|網盤[群資源]|(?:4k|蓝光|藍光|无损|無損)(?:影视|影視|电影|電影|资源|資源)|"
    r"(?:电影|電影|动画|動畫|动漫|動漫|美剧|美劇|电子书|電子書)[\s/｜|]*(?:分享|资源|資源|下载|下載)|"
    r"资源站|資源站|写\s*真|黑客工具|免[流杀殺]|开盒|開盒|料群|机场推荐|機場推薦|"
    r"薅羊毛|薅死羊|空投|返佣|电报广告|電報廣告|电报营销|電報營銷|兼职日结|兼職日結|"
    r"搜群|搜全能搜|看片|吃瓜|爆料|网赚|網賺|白嫖",
    re.I,
)

TG_TOPICS = {
    "tech": "技术开发", "vps": "网络与服务器", "learning": "学习教育",
    "ios": "数码与工具", "software": "数码与工具", "ai": "技术开发",
    "local": "旅行与本地", "interest": "", "life": "生活美食", "games": "游戏娱乐",
    "news": "新闻资讯", "books": "文化艺术", "fun": "游戏娱乐", "wallpaper": "设计摄影",
    "jobs": "职业与求职", "blog": "文化艺术", "chat": "", "deals": "生活美食",
}
IT_GOOD = {
    "社群": "", "软件": "数码与工具", "播客": "影音与音乐", "Telegram": "数码与工具",
    "地区群": "旅行与本地", "媒体": "新闻资讯", "": "数码与工具",
}
CORGI_TOPICS = {
    "资讯": "新闻资讯", "少数派": "数码与工具", "开发、技术交流": "技术开发",
    "IDE、Editor": "技术开发", "服务搭建": "网络与服务器", "吐槽": "数码与工具",
    "路由": "网络与服务器", "软件": "数码与工具", "读书": "文化艺术",
    "书法": "文化艺术", "网络 VPS": "网络与服务器",
}
RECTG_TOPICS = {
    "新闻快讯": "新闻资讯", "数码科技": "数码与工具", "开发运维": "技术开发",
    "软件工具": "数码与工具", "音乐音频": "影音与音乐", "游戏娱乐": "游戏娱乐",
    "学习阅读": "学习教育", "创意设计": "设计摄影", "生活消费": "生活美食",
    "地区社群": "旅行与本地", "体育运动": "体育健康",
}


def tgrpg(path):
    doc = json.loads(path.read_text(encoding="utf-8"))
    if doc.get("generatedAt") != "2026-11-15T07:30:53.228Z":
        raise ValueError("use only the known CC BY 4.0 TGrpg snapshot")
    for item in doc["entries"]:
        kind, category = item["kind"], item["category"]
        if kind in {"group", "channel"} and item.get("lang") == "zh" and category in TG_TOPICS:
            yield item["username"], item["title"], kind, TG_TOPICS[category], TGRPG, "目录标注中文"


def itgoyo(path):
    kind, section = "", ""
    for line in path.read_text(encoding="utf-8").splitlines():
        if line.strip() == "### 群组 Group":
            kind, section = "group", ""
        elif line.strip() == "##### 频道 Channel":
            kind, section = "channel", ""
        elif line.strip() == "##### 机器人 Bot":
            break
        elif line.startswith("###### "):
            section = line[7:].strip()
        elif kind and (match := ITGOYO_ROW.fullmatch(line.strip())):
            title, link, actual = match.groups()
            if link.casefold() == actual.casefold():
                # Keep declarations even in excluded sections so the collector
                # can reject a competing type in a stronger source.
                use_title = title if section in IT_GOOD else "—"
                yield link, use_title, kind, IT_GOOD.get(section, ""), ITGOYO, ""


def corgi(path):
    section = ""
    for line in path.read_text(encoding="utf-8").splitlines():
        if line.startswith(("## ", "### ")):
            section = line.lstrip("#").strip()
        elif (match := re.fullmatch(r"<h[23][^>]*>([^<]+)</h[23]>", line.strip())):
            section = match[1]
        elif (match := CORGI_ROW.fullmatch(line.strip())):
            mark, title, link = match.groups()
            if section in CORGI_TOPICS:
                yield link, title.rstrip("：:"), "group" if mark == "💬" else "channel", CORGI_TOPICS[section], CORGI, ""


def nested_directory(path, credit, kind_map, *, require_review):
    doc = json.loads(path.read_text(encoding="utf-8"))
    for block in doc["types"]:
        kind = kind_map.get(block.get("name"))
        if not kind:
            continue
        for category in block["categories"]:
            name = category["fullName"].split()[-1]
            if name not in RECTG_TOPICS:
                continue
            for item in category["items"]:
                if not item.get("reviewPending", require_review) and not item.get("listConflict", require_review):
                    yield item["url"], item["title"], kind, RECTG_TOPICS[name], credit, ""


def rectg(path):
    return nested_directory(path, RECTG, {"频道": "channel"}, require_review=True)


def littlexinle(path):
    return nested_directory(path, LITTLEXINLE, {"频道": "channel", "群组": "group"}, require_review=False)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for arg in ("tgrpg", "itgoyo", "corgi", "rectg", "littlexinle"):
        parser.add_argument("--" + arg, type=Path)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    with args.output.open("x", encoding="utf-8", newline="") as file:
        writer = csv.writer(file, delimiter="\t")
        writer.writerow(("url", "title", "type", "topic", "source", "description"))
        for name, adapter in (("tgrpg", tgrpg), ("littlexinle", littlexinle), ("corgi", corgi), ("rectg", rectg), ("itgoyo", itgoyo)):
            if (path := getattr(args, name)) is None:
                continue
            for link, title, kind, topic, source, description in adapter(path):
                if EXCLUDED.search(title + " " + link):
                    continue
                writer.writerow((link, title, kind, topic, source, description))


if __name__ == "__main__":
    main()
