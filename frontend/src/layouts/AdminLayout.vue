<!-- Left sidebar layout adapted from youlaitech/vue3-element-admin (MIT).
     See docs/vue3-element-admin-integration.md for pinned upstream sources. -->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { ElMessage } from "element-plus";
import {
  TopRight,
  Expand,
  Close,
  SwitchButton,
  Key,
  Refresh,
} from "../lib/icons";
import Brand from "../components/Brand.vue";
import ThemeSwitcher from "../components/ThemeSwitcher.vue";
import LayoutSidebar from "../components/admin-framework/LayoutSidebar.vue";
import LayoutTagsView from "../components/admin-framework/LayoutTagsView.vue";
import { useAuth } from "../lib/auth";
import {
  adminNavigation,
  filterAdminNavigation,
  findAdminNavigationTrail,
  type AdminNavigationItem,
} from "../lib/adminNavigation";
import "../admin-framework.css";

const route = useRoute(),
  router = useRouter(),
  auth = useAuth();
const mobileQuery = window.matchMedia("(max-width: 767px)");
const mobile = ref(mobileQuery.matches),
  open = ref(false),
  collapsed = ref(false);
const sidebar = ref<HTMLElement>(),
  menuTrigger = ref<HTMLButtonElement>();
const refreshKey = ref(0),
  refreshingAccess = ref(false);
try {
  collapsed.value =
    localStorage.getItem("starindex.admin.sidebar") === "collapsed";
} catch {}
const nav = computed(() => filterAdminNavigation(adminNavigation, auth.can));
const activeTrail = computed(() =>
  findAdminNavigationTrail(nav.value, route.path.replace(/\/+$/, "")),
);
const breadcrumbs = computed(() => [
  ...activeTrail.value
    .filter((item) => item.children)
    .map((item) => item.label),
  String(route.meta.title || "工作空间"),
]);
const displayName = computed(
  () =>
    auth.users.admin?.display_name || auth.users.admin?.username || "管理员",
);
const roleLabel = computed(() =>
  auth.access.super
    ? "超级管理员"
    : auth.access.roles.map((role) => role.name).join("、") || "管理员",
);
const isSidebarCollapsed = computed(() => !mobile.value && collapsed.value);
const previousBodyOverflow = document.body.style.overflow;
function syncViewport(event: MediaQueryListEvent) {
  mobile.value = event.matches;
  open.value = false;
}
mobileQuery.addEventListener("change", syncViewport);
watch([mobile, open], () => {
  document.body.style.overflow =
    mobile.value && open.value ? "hidden" : previousBodyOverflow;
});
onBeforeUnmount(() => {
  mobileQuery.removeEventListener("change", syncViewport);
  document.body.style.overflow = previousBodyOverflow;
});
function expandNavigation() {
  collapsed.value = false;
  try {
    localStorage.setItem("starindex.admin.sidebar", "expanded");
  } catch {}
}
async function toggleNavigation() {
  if (!mobile.value) {
    collapsed.value = !collapsed.value;
    try {
      localStorage.setItem(
        "starindex.admin.sidebar",
        collapsed.value ? "collapsed" : "expanded",
      );
    } catch {}
    return;
  }
  open.value = !open.value;
  await nextTick();
  if (open.value)
    (
      sidebar.value?.querySelector<HTMLElement>('[aria-current="page"]') ||
      sidebar.value?.querySelector<HTMLElement>('[role="menuitem"]') ||
      sidebar.value?.querySelector<HTMLElement>("a[href]")
    )?.focus();
}
async function closeNavigation(restoreFocus = true) {
  const wasOpen = open.value;
  open.value = false;
  await nextTick();
  if (wasOpen && mobile.value) {
    if (restoreFocus) menuTrigger.value?.focus();
    else document.querySelector<HTMLElement>("#main")?.focus();
  }
}
watch(
  () => route.fullPath,
  () => closeNavigation(false),
);
function navigationKeydown(event: KeyboardEvent) {
  if (!mobile.value || !open.value) return;
  if (event.key === "Escape") {
    event.preventDefault();
    closeNavigation();
  } else if (event.key === "Tab") {
    const items = Array.from(
      sidebar.value?.querySelectorAll<HTMLElement>(
        'a[href], button:not([disabled]), [tabindex="0"]',
      ) || [],
    ).filter((item) => item.getClientRects().length > 0);
    const first = items[0],
      last = items.at(-1);
    if (!first || !last) return;
    if (
      event.shiftKey &&
      (document.activeElement === first ||
        !sidebar.value?.contains(document.activeElement))
    ) {
      event.preventDefault();
      last.focus();
    } else if (!event.shiftKey && document.activeElement === last) {
      event.preventDefault();
      first.focus();
    }
  }
}
async function refreshPermissions() {
  if (refreshingAccess.value) return;
  refreshingAccess.value = true;
  try {
    if (!(await auth.ensure("admin"))) {
      await router.replace("/admin/login");
      return;
    }
    const permission = route.meta.permission;
    if (typeof permission === "string" && !auth.can(permission))
      await router.replace(firstReadablePath(nav.value) || "/admin/no-access");
    else refreshKey.value++;
    ElMessage.success("权限已更新");
  } finally {
    refreshingAccess.value = false;
  }
}
function firstReadablePath(items: AdminNavigationItem[]): string | undefined {
  for (const item of items) {
    if (item.path) return item.path;
    if (item.children) {
      const path = firstReadablePath(item.children);
      if (path) return path;
    }
  }
}
async function logout() {
  try {
    await auth.logout("admin");
    await router.push("/admin/login");
  } catch (error) {
    ElMessage.error((error as Error).message);
  }
}
function handleAccount(command: string) {
  if (command === "logout") logout();
  if (command === "permissions") refreshPermissions();
}
</script>

<template>
  <div
    class="va-layout"
    :class="{
      'is-collapsed': isSidebarCollapsed,
      'is-mobile': mobile,
      'is-sidebar-open': open,
    }"
    @keydown="navigationKeydown"
  >
    <div
      v-if="mobile && open"
      class="va-overlay"
      aria-hidden="true"
      @click="closeNavigation()"
    />
    <aside
      id="admin-navigation"
      ref="sidebar"
      class="va-sidebar"
      :inert="mobile && !open"
      :aria-hidden="mobile && !open ? true : undefined"
      :role="mobile && open ? 'dialog' : undefined"
      :aria-modal="mobile && open ? true : undefined"
      aria-label="管理导航"
    >
      <div class="va-sidebar__brand">
        <Brand admin @click="closeNavigation(false)" />
        <button
          v-if="mobile"
          class="va-icon-button"
          type="button"
          aria-label="关闭导航"
          @click="closeNavigation()"
        >
          <el-icon aria-hidden="true"><Close /></el-icon>
        </button>
      </div>
      <div class="va-sidebar__caption" aria-hidden="true">
        <span>WORKSPACE</span><small>管理工作空间</small>
      </div>
      <el-scrollbar class="va-sidebar__scroll">
        <nav aria-label="后台导航">
          <LayoutSidebar
            :data="nav"
            :collapsed="isSidebarCollapsed"
            @navigate="closeNavigation(false)"
            @expand="expandNavigation"
          />
          <p v-if="!nav.length" class="va-sidebar__empty">
            暂未分配可访问的菜单
          </p>
        </nav>
      </el-scrollbar>
      <div class="va-sidebar__identity">
        <span class="va-avatar">{{ displayName.slice(0, 1) }}</span>
        <div>
          <strong>{{ displayName }}</strong><small :title="roleLabel">{{
            roleLabel
          }}</small>
        </div>
      </div>
    </aside>
    <div class="va-workspace" :inert="mobile && open">
      <div class="va-header">
        <header class="va-navbar">
          <div class="va-navbar__location">
            <button
              ref="menuTrigger"
              type="button"
              class="va-icon-button"
              :aria-expanded="mobile ? open : !collapsed"
              aria-controls="admin-navigation"
              :aria-label="
                mobile ? '打开导航' : collapsed ? '展开侧栏' : '收起侧栏'
              "
              @click="toggleNavigation"
            >
              <el-icon aria-hidden="true"><Expand /></el-icon>
            </button>
            <nav class="va-breadcrumb" aria-label="当前位置">
              <ol>
                <li
                  v-for="(label, index) in breadcrumbs"
                  :key="index"
                  :class="{ 'is-parent': index < breadcrumbs.length - 1 }"
                >
                  <span
                    v-if="index"
                    class="va-breadcrumb__divider"
                    aria-hidden="true"
                    >/</span
                  >
                  <span
                    :aria-current="
                      index === breadcrumbs.length - 1 ? 'page' : undefined
                    "
                    >{{ label }}</span
                  >
                </li>
              </ol>
            </nav>
          </div>
          <div class="va-navbar__actions">
            <a href="/" target="_blank" rel="noopener" class="va-visit-site"
              >访问网站<el-icon aria-hidden="true"><TopRight /></el-icon
            ></a>
            <ThemeSwitcher />
            <el-dropdown trigger="click" @command="handleAccount">
              <button
                type="button"
                class="va-account"
                aria-label="管理员账户菜单"
              >
                <span class="va-avatar">{{
                  displayName.slice(0, 1)
                }}</span><span class="va-account__name">{{ displayName }}</span>
              </button>
              <template #dropdown>
                <el-dropdown-menu>
                  <el-dropdown-item disabled
                    ><el-icon><Key /></el-icon>{{ roleLabel }}</el-dropdown-item
                  >
                  <el-dropdown-item
                    command="permissions"
                    :disabled="refreshingAccess"
                    ><el-icon><Refresh /></el-icon>刷新权限</el-dropdown-item
                  >
                  <el-dropdown-item divided command="logout"
                    ><el-icon><SwitchButton /></el-icon
                    >退出登录</el-dropdown-item
                  >
                </el-dropdown-menu>
              </template>
            </el-dropdown>
          </div>
        </header>
        <LayoutTagsView
          :navigation="nav"
          :identity="auth.users.admin?.id || ''"
          @refresh="refreshKey++"
        />
      </div>
      <main id="main" class="va-main admin-main" tabindex="-1">
        <router-view v-slot="{ Component }"
          ><component :is="Component" :key="`${route.path}:${refreshKey}`"
        /></router-view>
      </main>
      <footer class="va-footer">
        <span>STARINDEX CONSOLE</span><span>连接内容，让管理更从容。</span>
      </footer>
    </div>
  </div>
</template>
