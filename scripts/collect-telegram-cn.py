#!/usr/bin/env python3
"""Prepare an offline catalog batch from vetted, reusable public directories.

Input UTF-8 TSV header: url, title, type, and optionally topic, source,
description. Only use material you have permission to republish. This script
never contacts Telegram or checks whether a directory entry is still live.
"""

from __future__ import annotations

import argparse
import csv
import json
import re
import sys
import unicodedata
from collections import Counter, defaultdict
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from urllib.parse import parse_qsl, urlsplit


HANDLE = re.compile(r"[a-zA-Z0-9_]{4,32}")
HOSTS = {"t.me", "www.t.me", "telegram.me", "www.telegram.me"}
RESERVED = set(
    "joinchat addstickers addemoji addlist share proxy socks login invoice "
    "setlanguage addtheme contact boost giftcode confirmphone settings iv bg "
    "premium stars business passport ton tg".split()
)
TYPES = {"group": "group", "群组": "group", "群組": "group",
         "channel": "channel", "频道": "channel", "頻道": "channel"}
HAN = re.compile(r"[\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff\U00020000-\U000323af]")
KANA_HANGUL = re.compile(r"[\u3040-\u30ff\u31f0-\u31ff\u1100-\u11ff\uac00-\ud7af]")
CHINESE_CLUE = re.compile(
    r"中文|汉语|漢語|普通话|普通話|华语|華語|國語|国语|交流群|討論|讨论|分享|"
    r"学习|學習|频道|頻道|群组|群組|社区|社區|资讯|資訊|教程|新闻|新聞|欢迎|歡迎"
)
CONTACT = re.compile(
    r"(?i)(?:https?://|www\.|t\.me/)\S+|(?<![\w@])@[a-z0-9_]{4,32}\b|"
    r"[\w.%+\-]+@[\w.\-]+\.[a-z]{2,}|(?<!\d)(?:\+?\d[ .()\-]?){8,15}(?!\d)"
)
RISK = re.compile(
    r"(?ix)(?:"
    r"色情|成人视频|成人影片|成人频道|成人頻道|成人群|成人资源|成人資源|"
    r"黄片|黃片|约炮|約炮|裸聊|裸照|偷拍|卖淫|賣淫|嫖娼|"
    r"性交易|赌博|賭博|博彩|赌场|賭場|六合彩|"
    r"刷单|刷單|灰产|灰產|黑产|黑產|撞库|撞庫|钓鱼工具|釣魚工具|"
    r"暗网交易|暗網交易|出售账号|出售帳號|盗号|盜號|社工库|社工庫|"
    r"数据泄露|數據洩露|银行卡买卖|銀行卡買賣|接码平台|接碼平台|"
    r"洗钱|洗錢|跑分平台|跑分兼职|跑分兼職|假币|假幣|枪支交易|槍支交易|"
    r"毒品交易|冰毒|贩毒|販毒|代购毒品|代購毒品|"
    r"盗版|盜版|破解合集|破解软件|破解軟體|影视网盘|影視網盤|"
    r"盗版影视|盜版影視|资源搬运|資源搬運|影视资源|影視資源|"
    r"高收益|稳赚|穩賺|带单|帶單|内幕消息|內幕消息|"
    r"(?<![a-z])(?:nsfw|porn|xxx|doxx?|gambling|keygen|warez)(?![a-z])"
    r")"
)
TOPICS = {
    "技术开发": r"技术|技術|开发|開發|编程|程式|工程师|工程師|开源|開源|算法|程式設計|程序员|程式員|人工智能|人工智慧|机器学习|機器學習|\b(?:python|golang|javascript|linux|docker|github|ai|android|devops|rust)\b",
    "网络与服务器": r"服务器|伺服器|服務器|独服|獨服|主机|主機|网络运维|網路維運|域名|網域|数据中心|資料中心|网络安全|網路安全|\b(?:idc|vps|dns|cdn|ipv6)\b",
    "学习教育": r"学习|學習|教育|课程|課程|考试|考試|教程|教學|外语|外語|留学|留學|考研|大学|大學|教师|教師",
    "新闻资讯": r"新闻|新聞|资讯|資訊|媒体|媒體|日报|日報|報導|报道|时事|時事|评论|評論",
    "文化艺术": r"文化|艺术|藝術|阅读|閱讀|读书|讀書|书籍|書籍|书评|書評|文学|文學|历史|歷史|博物|戏剧|戲劇|展览|展覽",
    "设计摄影": r"设计|設計|摄影|攝影|插画|插畫|字体|字體|视觉|視覺|壁纸|壁紙|修图|修圖|\bfigma\b",
    "生活美食": r"生活|美食|食谱|食譜|烹饪|烹飪|烘焙|咖啡|茶飲|园艺|園藝|宠物|寵物|家居",
    "旅行与本地": r"旅行|旅游|旅遊|本地|城市|机票|機票|签证|簽證|交通|港铁|港鐵|住宿|徒步|户外|戶外",
    "影音与音乐": r"影音|影视|影視|影评|影評|電影|电影|音乐|音樂|唱片|播客|廣播|广播|节奏|節奏|动画|動畫|动漫|動漫",
    "游戏娱乐": r"游戏|遊戲|电竞|電競|桌游|桌遊|娱乐|娛樂|二次元|\b(?:steam|minecraft|nintendo)\b",
    "科学科普": r"科学|科學|科普|天文|气象|氣象|生物学|生物學|物理|医学|醫學|自然|科研|学术|學術",
    "体育健康": r"体育|體育|运动|運動|足球|篮球|籃球|健身|跑步|健康|羽毛球|单车|單車",
    "职业与求职": r"求职|求職|招聘|职场|職場|就业|就業|远程工作|遠端工作|实习|實習|面试|面試|简历|履歷",
    "商业与经济": r"商业|商業|经济|經濟|市场观察|市場觀察|创业|創業|财报|財報|财经|財經|金融|投资|投資|区块链|區塊鏈",
    "数码与工具": r"数码|數碼|工具|效率|软件|軟件|軟體|硬件|硬體|手[机機]|系统|系統|使用技巧|\b(?:ios|ipad|iphone|macos|windows)\b",
    "公益与社区": r"公益|志愿|志願|环保|環保|义工|義工|同好|社区|社區",
}
COMPILED_TOPICS = {key: re.compile(value, re.I) for key, value in TOPICS.items()}


@dataclass
class Candidate:
    url: str
    title: str
    kind: str
    topic: str
    source: str
    desc: str
    file: str
    line: int


def clean_text(text: str) -> str:
    # Normalize for cross-source comparison while preserving traditional Han,
    # emoji and ordinary punctuation in visible labels.
    text = unicodedata.normalize("NFC", text)
    text = "".join(" " if unicodedata.category(c) in {"Cc", "Cf"} else c for c in text)
    return " ".join(text.split())


def canonical(raw: str) -> str | None:
    raw = raw.strip()
    bare = raw[1:] if raw.startswith("@") else raw
    if HANDLE.fullmatch(bare):
        handle = bare
    else:
        if any(c.isspace() or c == "\\" or unicodedata.category(c) in {"Cc", "Cf"} for c in raw):
            return None
        if "://" not in raw:
            raw = "https://" + raw
        try:
            parts = urlsplit(raw)
            if parts.scheme not in ("https", "http") or parts.netloc.lower() not in HOSTS:
                return None
            # Accept benign tracking links. Reject commands and message topics
            # embedded in otherwise profile-shaped deep links.
            args = parse_qsl(parts.query, keep_blank_values=True, max_num_fields=20)
            if any(not key.lower().startswith("utm_") for key, _ in args):
                return None
        except ValueError:
            return None
        hit = re.fullmatch(r"/(?:s/)?([a-zA-Z0-9_]{4,32})/?", parts.path)
        if hit is None:
            return None
        handle = hit[1]
    handle = handle.lower()
    if handle in RESERVED:
        return None
    return f"https://t.me/{handle}"


def looks_chinese(title: str, desc: str) -> bool:
    for text in (title, desc):
        han_count = len(HAN.findall(text))
        if len(KANA_HANGUL.findall(text)) > 0:
            continue
        if han_count >= 4 or CHINESE_CLUE.search(text):
            return True
    return False


def classify(candidate: Candidate) -> list[str]:
    text = " ".join((candidate.title, candidate.topic, candidate.desc))
    if candidate.topic in TOPICS:
        labels = [candidate.topic]
    else:
        labels = []
    labels.extend(key for key, rx in COMPILED_TOPICS.items() if key not in labels and rx.search(text))
    labels = labels[:3]
    return labels or ["综合交流" if candidate.kind == "group" else "综合内容"]


def read_tsv(path: Path):
    with path.open(encoding="utf-8-sig", newline="") as file:
        reader = csv.DictReader(file, delimiter="\t", strict=True)
        if not reader.fieldnames:
            return
        header = [s.strip().casefold() for s in reader.fieldnames]
        header = ["topic" if k == "subject" else "url" if k in {"username", "link"} else k for k in header]
        reader.fieldnames = header
        if not {"url", "title", "type"} <= set(header):
            raise ValueError(f"{path.name}: required TSV columns are url, title, type")
        if len(set(header)) != len(header):
            raise ValueError(f"{path.name}: ambiguous TSV columns")
        for values in reader:
            line = reader.line_num
            if not any(values.values()):
                continue
            if None in values:
                raise ValueError(f"{path.name}:{line}: unquoted tab or too many fields")
            yield line, values


def read_excludes(paths: list[Path]) -> set[str]:
    excluded = set()
    for path in paths:
        with path.open(encoding="utf-8-sig", newline="") as file:
            for line in csv.reader(file, delimiter="\t"):
                if line and line[0].strip().casefold() not in {"url", "username", "link"}:
                    url = canonical(line[0])
                    if url:
                        excluded.add(url)
    return excluded


def output_json(path: Path, value: dict):
    # A dated batch and its provenance must not replace an existing batch.
    # The enclosing runtime/report directory is created by the caller.
    with path.open("x", encoding="utf-8") as file:
        json.dump(value, file, ensure_ascii=False, indent=2, allow_nan=False)
        file.write("\n")


def prepare(paths: list[Path], excluded: set[str], limit: int | None, public_credit: bool = False):
    counts = Counter()
    outcomes = []
    buckets = defaultdict(list)
    declared = defaultdict(set)
    unsafe = set()
    for path in paths:
        for line, row in read_tsv(path):
            url = canonical(row["url"] or "")
            outcome = {"source_file": path.name, "source_row": line}
            if url:
                outcome["url"] = url
            provenance = clean_text(row.get("source") or "") or path.name
            outcome["source"] = provenance
            outcomes.append(outcome)
            title = clean_text(row["title"] or "")
            topic = clean_text(row.get("topic") or "")
            desc = clean_text(row.get("description") or "")
            kind = TYPES.get(clean_text(row["type"] or "").casefold())
            if not url:
                outcome["status"] = "invalid_or_non_profile"
            elif not kind or not title:
                outcome["status"] = "no_trusted_type_or_title"
            else:
                outcome["declared_type"] = kind
                declared[url].add(kind)
                # Only copy the permissioned title and short directory-written
                # description. Do not index third-party contact information.
                danger = unicodedata.normalize("NFKC", " ".join((title, topic, desc, url.rsplit("/", 1)[1])))
                safe_title = clean_text(CONTACT.sub(" ", title))
                safe_desc = clean_text(CONTACT.sub(" ", desc))
                if RISK.search(danger):
                    outcome["status"] = "content_excluded"
                    unsafe.add(url)
                elif not safe_title or not looks_chinese(safe_title, safe_desc):
                    outcome["status"] = "insufficient_chinese_signal"
                else:
                    candidate = Candidate(url, safe_title[:180].rstrip(), kind, topic,
                                          provenance, safe_desc[:300].rstrip(), path.name, line)
                    buckets[url].append((candidate, outcome))
    rows = []
    by_kind = Counter()
    by_topic = Counter()
    by_source = Counter()
    for url, entries in buckets.items():
        if url in unsafe:
            for _, outcome in entries:
                outcome["status"] = "content_excluded"
            continue
        if len(declared[url]) != 1:
            for _, outcome in entries:
                outcome["status"] = "conflicting_directory_types"
            continue
        if url in excluded:
            for _, outcome in entries:
                outcome["status"] = "excluded_existing"
            continue
        candidate, first = entries[0]
        if limit is not None and len(rows) >= limit:
            first["status"] = "batch_limit"
        else:
            topics = classify(candidate)
            resource_type = "群组" if candidate.kind == "group" else "频道"
            tags = ", ".join(["中文" + resource_type, *topics])
            description = candidate.desc or f"公开中文{resource_type}；主题：{'、'.join(topics)}。"
            if public_credit:
                description += (
                    f" 类型与主题整理自公开目录：{candidate.source}。"
                    " 个别链接可能已变更。"
                )
            rows.append({
                "title": candidate.title,
                "url": candidate.url,
                "type": candidate.kind,
                "description": description,
                "tags": tags,
                "source_file": candidate.file,
                "source_row": candidate.line,
            })
            first["status"] = "selected"
            first["output_row"] = len(rows)
            first["topics"] = topics
            by_kind[candidate.kind] += 1
            by_topic[topics[0]] += 1
            by_source[candidate.source] += 1
        for _, outcome in entries[1:]:
            outcome["status"] = "duplicate_input"
    counts.update(row["status"] for row in outcomes)
    report = {
        "created_at": datetime.now(timezone.utc).isoformat(timespec="seconds"),
        "mode": "offline_curated_directory",
        "availability_verified": False,
        "input_rows": len(outcomes),
        "counts": dict(sorted(counts.items())),
        "selected_by_type": dict(sorted(by_kind.items())),
        "selected_by_primary_topic": dict(sorted(by_topic.items())),
        "selected_by_source": dict(sorted(by_source.items())),
        "provenance": outcomes,
    }
    return {"rows": rows}, report


def main() -> int:
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--input", type=Path, action="append", required=True)
    cli.add_argument("--exclude", type=Path, action="append", default=[],
                     help="known URLs or handles (first TSV column, optional header)")
    cli.add_argument("--output", required=True, type=Path, help="new Go importer JSON file")
    cli.add_argument("--report", required=True, type=Path, help="new provenance JSON file")
    cli.add_argument("--limit", type=int, help="maximum accepted links in this batch")
    cli.add_argument("--public-credit", action="store_true",
                     help="include directory-provided attribution in the visible description")
    args = cli.parse_args()
    if args.limit is not None and not 1 <= args.limit <= 100_000:
        cli.error("--limit must be between 1 and 100000")
    if args.output.resolve() == args.report.resolve() or args.output.exists() or args.report.exists():
        cli.error("output and report must be distinct new files")
    if not args.output.parent.is_dir() or not args.report.parent.is_dir():
        cli.error("create the output and report directories first")
    try:
        batch, report = prepare(args.input, read_excludes(args.exclude), args.limit, args.public_credit)
        if len(batch["rows"]) > 100_000:
            cli.error("the Go importer accepts at most 100000 rows per batch; use --limit")
        output_json(args.report, report)
        output_json(args.output, batch)
    except (OSError, ValueError, csv.Error) as err:
        print(f"batch preparation failed: {err}", file=sys.stderr)
        return 1
    summary = {key: value for key, value in report.items() if key != "provenance"}
    print(json.dumps(summary, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
