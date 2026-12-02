# 2026-12-02 界面与权限升级验收

## 实现范围

- 按固定上游版本移植 `vue3-element-admin` 的布局、递归菜单和页签代码，来源及 MIT 许可见 `vue3-element-admin-integration.md`。
- 管理员身份仍使用 Go 管理员会话，普通用户与管理员身份分离；服务端动作权限、字段读写权限继续生效。
- 角色编辑支持模块/字段查找、授权汇总与按模块批量配置。`access.manage` 仍限超级管理员，不允许普通角色自提权。
- 蓝白企业首页、玻璃分类卡片、单处流光；统一网站、后台、登录、账户与安装页面的明暗主题。
- 无数据库结构变更，无新增运行时依赖。

## 自动验证

- `sh scripts/build.sh`：Vue TypeScript 检查和生产构建通过。
- `node --test frontend/tests/auth.test.mjs`：6 项通过，覆盖权限指令、权限撤回、并发身份检查、退出/切换身份竞态及管理员/用户身份隔离。
- 在 `server` 目录执行 `STARINDEX_TEST_MYSQL=1 ../runtime/tools/go/bin/go test ./internal/app -run 'Test(CatalogMySQL|RoleValidation|PermissionCatalogCompleteness|CatalogFieldFiltering)$' -count=1`：通过。
- MySQL 集成检查实际 HTTP 请求的字段过滤、拒绝写入隐藏字段、拒绝未授权归档和角色自提权、角色停用后的下一请求返回 403。
- `git diff --check` 通过。

## 浏览器验收

使用独立 Chromium 测试浏览器连接本地 Go `serve` 与真实开发数据库，未启动机器人或支付任务。

- 管理员真实登录成功；使用临时零余额账户验证用户登录、用户中心与账户页，临时账户已清理。
- 搜索“服务器”返回 12 条；下一页/上一页保持同一搜索快照，返回第一页的资源 ID 与原结果一致。
- 浅色/深色切换，跟随系统变化，手动偏好刷新后保留，浏览器标签同步，减少动态效果偏好下无持续动画。
- 1440px 桌面、375px 手机、812px 横屏检查；手机网站和后台资源列表均无整页横向溢出。
- 新建角色抽屉、各后台列表、账户中心与搜索结果暗色可读。
- 侧栏折叠后 Enter 打开目录并聚焦子项；手机抽屉 Esc 关闭并恢复触发按钮焦点。
- 关闭当前/全部页签在权限刷新时不再重新出现；尾斜线路由正确建立活动页签。
- 最终浏览器检查未出现 JavaScript 页面错误。

测试截图保存在本机忽略目录 `runtime/`，不提交含本地业务数据的截图。

## 主题下拉视觉调整

- 将共享 `ThemeSwitcher` 的原生 select 替换为 Element Plus 自定义菜单，前台、后台和后台登录页统一使用；沿用 Telegram iOS Icons 和明暗语义色，显示主题说明、选中高亮及勾选状态。
- 弹层挂载到 body，使用 232px 圆角玻璃面板和视口边界限制；触发按钮 44px 高，选项 58px 高。
- 生产构建与 `git diff --check` 通过。独立浏览器验证浅深色、系统跟随、刷新记忆、Enter/Space/方向键选择、Esc 焦点恢复、Tab 离开自动关闭；375px 手机及 812px 横屏无弹层越界，后台登录手机布局正常，无 JavaScript 页面错误。
- 无数据库结构变更，无新增依赖。
