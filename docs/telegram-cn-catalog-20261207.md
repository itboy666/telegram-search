# 中文 Telegram 群组、频道目录导入

## 2026-12-07 线上批次

批次标识：`cn_tg_20261207`。仅收录有公开用户名的主页链接，以及可再利用的目录名称、类型和主题标签；不采集群聊、成员、帖子、媒体或私人邀请。不根据数量补造数据。目录记录不是实时在线状态；少量样本另从项目自有页面交叉核实。

来源：

- TGrpg / TGBox：2026-11-15T07:30:53.228Z 快照及其 CC BY 4.0 许可证；不能以当前不同许可的列表替换。
- [TelegramGroup2](https://github.com/littlexinle/TelegramGroup2/tree/daaa5e968864356183889fb86af45f1dd1fa707b)：Apache-2.0，© 2026 Jack Vale。
- [RECTG](https://github.com/rooktwo/rectg/tree/f6a3393389ac31977e95db8a2b4acf52807b9f9f)：Apache-2.0，© 2026 Jack。
- [Telegram 中文圈列表](https://github.com/5icorgi/telegram-cn-list/tree/0bbcfb029679bac33031933c1a257ed32ae16786)：Apache-2.0，5icorgi 和贡献者。
- [Awesome Telegram](https://github.com/itgoyo/awesome-telegram/tree/2549865a7990d828b2815c1610479f0c690f157d)：MIT，© 2025 编程吴彦祖、代码蔡徐坤。

适配器只接纳明确分类的公开群组/频道。预处理器规范化链接，识别中文信号、清理联系方式、排除可能有侵权或滥用风险的条目，跳过跨来源类型冲突。当批复核暂缓清单由运营人员留存，不随源码发布。资源简介含公开来源、许可及变更说明。

| 项目 | 数量 |
| --- | ---: |
| 导入文件（初筛、复核后） | 642 |
| 已存在，跳过 | 30 |
| 实际新增且已发布：群组 | 327 |
| 实际新增且已发布：频道 | 285 |
| 复跑预检预计新增 | 0 |

导入后的全库公开数量为群组 1,470、频道 105,292，包含既有的非中文记录。公开搜索已实测 Fedora 群组、RSSHub 群组和中文維基新聞廣播頻道。

输入、许可证和正式报告由运营人员按批次归档，报告保留新增 ID 和链接。如需下架，只处理报告标为 `inserted`、并仍匹配批次及规范化链接的记录，不按 ID 范围或关键词整批删除。

## 复跑方式

`scripts/prepare-telegram-cn-sources.py` 将上述固定的本地来源文件转为 TSV。`scripts/collect-telegram-cn.py` 接受 UTF-8 TSV（`url`、`title`、`type`，可加 `topic`、`source`、`description`），全程离线：

```sh
python3 scripts/collect-telegram-cn.py \
  --input /path/to/candidates.tsv \
  --exclude /path/to/private/hold.tsv \
  --public-credit \
  --output /new/private/path/resources.json \
  --report /new/private/path/provenance.json

runtime/starindex import --root . --file /new/private/path/resources.json --source cn_tg_20261207
```

先检查预检报告，再按需用相同文件追加 `--apply`。Go 导入器会再次对资源和投稿查重，不覆盖已有数据。新一批应使用新标识、固定来源快照及独立报告。
