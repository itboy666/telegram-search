import csv
import json
import runpy
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


SCRIPT = Path(__file__).resolve().parents[1] / "scripts" / "collect-telegram-cn.py"
NS = runpy.run_path(str(SCRIPT))


class CollectorTest(unittest.TestCase):
    def test_profiles_only(self):
        canonical = NS["canonical"]
        for link in [
            "@Good_Group", "good_group", "t.me/good_group",
            "http://telegram.me/Good_Group/?utm_source=example",
            "https://t.me/s/Good_Group",
        ]:
            with self.subTest(link=link):
                self.assertEqual(canonical(link), "https://t.me/good_group")
        for link in [
            "https://t.me/good_group/123", "https://t.me/+PrivateInvite",
            "https://t.me/joinchat/PrivateInvite", "https://t.me/c/123456",
            "https://t.me/addlist", "https://t.me/good_group?start=123",
            "https://t.me:443/good_group", "https://t.me@good_group",
            "https://t.me.invalid/good_group", "https://user@t.me/good_group",
            "https://t.me/good_group%2f123", "https://t.me/go od_group",
        ]:
            with self.subTest(link=link):
                self.assertIsNone(canonical(link))

    def test_language_signal(self):
        looks_chinese = NS["looks_chinese"]
        self.assertTrue(looks_chinese("Open source 社區", ""))
        self.assertTrue(looks_chinese("Photography", "用繁體中文分享照片"))
        self.assertFalse(looks_chinese("Photography", ""))
        self.assertFalse(looks_chinese("日本旅行と京都散策", ""))

    def test_offline_batch_separates_provenance_without_touching_rejected_entries(self):
        with tempfile.TemporaryDirectory() as directory:
            base = Path(directory)
            tsv = base / "candidates.tsv"
            with tsv.open("w", encoding="utf-8", newline="") as file:
                records = csv.writer(file, delimiter="\t")
                records.writerows([
                    ["url", "title", "type", "topic", "source", "description"],
                    ["@good_group", "开源开发聊天", "群组", "技术开发", "reviewed",
                     "参与开发交流：contact@example.net @Some_Person https://example.net/"],
                    ["https://t.me/s/Good_Group", "源代码学习交流", "group", "", "second", ""],
                    ["@good_channel", "美食与烹饪杂谈", "channel", "", "reviewed", ""],
                    ["@conflict", "开源开发聊天", "group", "", "reviewed", ""],
                    ["@conflict", "Open source", "channel", "", "second", ""],
                    ["@existing", "冰箱咖啡与料理", "group", "", "reviewed", ""],
                    ["@unsafe", "户外旅行群组", "group", "", "reviewed", ""],
                    ["@unsafe", "盗版影视资源", "group", "", "second", ""],
                    ["https://t.me/good_group/123", "源代码学习交流", "group", "", "", ""],
                    ["@nottype", "源代码学习交流", "", "", "", ""],
                ])
            excludes = base / "excluded.tsv"
            excludes.write_text("url\nhttps://t.me/Existing\n", encoding="utf-8")
            output = base / "import.json"
            report = base / "report.json"
            cmd = [
                sys.executable, str(SCRIPT), "--input", str(tsv), "--exclude", str(excludes),
                "--output", str(output), "--report", str(report),
            ]
            subprocess.run(cmd, capture_output=True, check=True)
            batch = json.loads(output.read_text())
            audit = json.loads(report.read_text())
            self.assertFalse(audit["availability_verified"])
            self.assertEqual(audit["selected_by_type"], {"group": 1, "channel": 1})
            self.assertEqual(audit["counts"], {
                "conflicting_directory_types": 1, "content_excluded": 2, "duplicate_input": 1,
                "excluded_existing": 1, "invalid_or_non_profile": 1, "insufficient_chinese_signal": 1,
                "no_trusted_type_or_title": 1, "selected": 2,
            })
            self.assertEqual(batch["rows"][0]["description"], "参与开发交流：")
            self.assertIn("技术开发", batch["rows"][0]["tags"])
            self.assertIn("生活美食", batch["rows"][1]["description"])
            self.assertEqual(batch["rows"][0]["source_row"], 2)
            self.assertEqual(audit["provenance"][0]["source"], "reviewed")
            self.assertNotEqual(subprocess.run(cmd, capture_output=True).returncode, 0)


if __name__ == "__main__":
    unittest.main()
