# vue3-element-admin 接入记录

2026-12-02 接入上游 `https://github.com/youlaitech/vue3-element-admin`，
固定源码版本 `3afbb6343f1a765219061c6eab93ecd29a05fa85`。
上游采用 MIT License，完整许可保留在 `docs/third-party/vue3-element-admin.LICENSE`。

## 已接入的代码

| 上游源码                                                         | 项目内适配                                                                                                       |
| ---------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------- |
| `src/layouts/modes/LeftLayout.vue`、`src/layouts/BaseLayout.vue` | `frontend/src/layouts/AdminLayout.vue`：固定侧栏、可折叠布局、移动遮罩、导航与页签分层                           |
| `src/layouts/components/LayoutSidebar.vue`                       | `frontend/src/components/admin-framework/LayoutSidebar.vue`：Element Plus 菜单、展开状态、祖先高亮               |
| `src/layouts/components/LayoutSidebarItem.vue`                   | `frontend/src/components/admin-framework/LayoutSidebarItem.vue`：叶子菜单与递归子菜单                            |
| `src/layouts/components/LayoutTagsView.vue`                      | `frontend/src/components/admin-framework/LayoutTagsView.vue`：页签、滚轮导航、刷新、关闭当前/其他/左侧/右侧/全部 |
| `src/stores/tags-view.ts`                                        | `frontend/src/components/admin-framework/useTagsView.ts`：访问视图去重、固定页签、增删与批量关闭                 |
| `src/directives/permission/index.ts` 的 `v-has-perm` 接口        | `frontend/src/directives/permission.ts`：权限声明指令，适配 Go `auth.hasPerm` 并响应权限变化                     |

这是源码集成，保留项目现有 Vue / Element Plus / Pinia / Vue Router 构建工具链。
未引入上游 Mock、演示账号、演示接口、Java 后端、无关业务或整套模板依赖。
图标使用项目现有 Telegram iOS Icons；主题由全站 `ThemeSwitcher` 和 CSS 变量统一管理。

## Go 权限适配

- 登录身份继续从 `/admin/api/me` 的管理员会话获取，普通用户会话不可用于后台。
- 菜单来源为 `adminNavigation.ts`，根据 Go 返回的 `access.permissions` 递归过滤。无可访问子项的目录隐藏。
- 原有路由守卫及 Go API 的鉴权保持生效。菜单隐藏只改善界面，不能替代服务端校验。
- 原有管理员、角色权限、操作权限、字段读写权限管理继续使用真实 Go API。
- 当前账号的访问页签只保存在当前布局实例内，不跨管理员持久化；权限刷新时清除失效页签。
- 顶栏账户菜单提供「刷新权限」，重新获取 `/admin/api/me` 并检查当前页面访问权。
- 默认固定页签为当前管理员有权访问的第一个菜单，不依赖工作台权限。

## 交互适配

- 用户管理继续为一级菜单；管理员管理、角色与权限为系统管理下二级菜单。递归结构可承载更多层级。
- 桌面侧栏宽 248px、折叠宽 76px，折叠偏好保存在本地；手机使用抽屉，支持 Esc、焦点循环、背景 inert。
- 页签保留路由查询参数，最多 24 个；当前页刷新只重新创建当前业务组件，不整页刷新。
- 不缓存业务组件实例，避免权限或余额变化后重新显示旧数据。每次切换业务页由页面现有逻辑读取最新数据。
- 所有界面颜色使用全站主题变量，遵循系统主题与用户手动主题选择；减少动态效果偏好下禁用侧栏过渡。

## 后续升级

从上游新版本比较以上文件的变化，将有效修复移植到本地适配组件。
不要覆盖 Go 认证、权限字段、业务路由或本项目图标来源；更新源码版本时同步更新此记录与许可证。
