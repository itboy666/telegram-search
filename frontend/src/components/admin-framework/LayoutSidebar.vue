<!-- Adapted from youlaitech/vue3-element-admin LayoutSidebar.vue (MIT). -->
<script setup lang="ts">
import { computed, nextTick, ref, watch } from "vue";
import { useRoute } from "vue-router";
import type { MenuInstance } from "element-plus";
import {
  findAdminNavigationTrail,
  type AdminNavigationItem,
} from "../../lib/adminNavigation";
import LayoutSidebarItem from "./LayoutSidebarItem.vue";

const props = defineProps<{
  data: AdminNavigationItem[];
  collapsed: boolean;
}>();
const emit = defineEmits<{ navigate: []; expand: [] }>();
const currentRoute = useRoute();
const menuRef = ref<MenuInstance>();
const activeMenuPath = computed(() => currentRoute.path.replace(/\/+$/, ""));
const expandedMenuIndexes = ref<string[]>([]);
const activeParents = computed(() =>
  findAdminNavigationTrail(props.data, activeMenuPath.value)
    .filter((item) => item.children)
    .map((item) => item.id),
);
function onMenuOpen(index: string) {
  if (!expandedMenuIndexes.value.includes(index))
    expandedMenuIndexes.value.push(index);
}
function onMenuClose(index: string) {
  expandedMenuIndexes.value = expandedMenuIndexes.value.filter(
    (item) => item !== index,
  );
}
function syncActiveParentMenus() {
  const menuEl = menuRef.value?.$el as HTMLElement | undefined;
  if (!menuEl) return;
  menuEl.querySelectorAll(".el-sub-menu").forEach((subMenu) => {
    subMenu.classList.toggle(
      "has-active-child",
      activeParents.value.includes(subMenu.getAttribute("data-path") || ""),
    );
  });
}
watch(
  [activeParents, () => props.collapsed],
  async () => {
    await nextTick();
    if (!props.collapsed)
      activeParents.value.forEach((id) => menuRef.value?.open(id));
    syncActiveParentMenus();
  },
  { immediate: true, flush: "post" },
);
watch(expandedMenuIndexes, () => nextTick(syncActiveParentMenus), {
  deep: true,
});
async function navigateWithKeys(event: KeyboardEvent) {
  if (
    event.altKey ||
    event.ctrlKey ||
    event.metaKey ||
    ![
      "ArrowDown",
      "ArrowUp",
      "ArrowLeft",
      "ArrowRight",
      "Home",
      "End",
      "Enter",
      " ",
    ].includes(event.key)
  )
    return;
  const row = (event.target as HTMLElement).closest<HTMLElement>(
    '[role="menuitem"]',
  );
  const root = menuRef.value?.$el as HTMLElement | undefined;
  if (!row || !root) return;
  const isCollapsedGroup =
    props.collapsed && row.classList.contains("el-sub-menu");
  if (["Enter", " "].includes(event.key) && !isCollapsedGroup) return;
  event.preventDefault();
  if (isCollapsedGroup && ["ArrowRight", "Enter", " "].includes(event.key)) {
    event.stopPropagation();
    const index = row.getAttribute("data-path") || "";
    emit("expand");
    await nextTick();
    menuRef.value?.open(index);
    await nextTick();
    const expandedRoot = menuRef.value?.$el as HTMLElement | undefined;
    const expandedGroup = Array.from(
      expandedRoot?.querySelectorAll<HTMLElement>(".el-sub-menu") || [],
    ).find((item) => item.getAttribute("data-path") === index);
    expandedGroup
      ?.querySelector<HTMLElement>('[role="menu"] [role="menuitem"]')
      ?.focus();
    return;
  }
  const rows = Array.from(
    root.querySelectorAll<HTMLElement>('[role="menuitem"]'),
  ).filter((item) => item.getClientRects().length);
  const index = rows.indexOf(row);
  let target: HTMLElement | undefined | null;
  if (event.key === "ArrowDown")
    target = rows[Math.min(index + 1, rows.length - 1)];
  if (event.key === "ArrowUp") target = rows[Math.max(index - 1, 0)];
  if (event.key === "Home") target = rows[0];
  if (event.key === "End") target = rows.at(-1);
  if (
    event.key === "ArrowRight" &&
    row.classList.contains("el-sub-menu") &&
    !props.collapsed
  ) {
    menuRef.value?.open(row.getAttribute("data-path") || "");
    await nextTick();
    target = row.querySelector<HTMLElement>('[role="menu"] [role="menuitem"]');
  }
  if (event.key === "ArrowLeft") {
    if (row.classList.contains("is-opened"))
      menuRef.value?.close(row.getAttribute("data-path") || "");
    else target = row.parentElement?.closest<HTMLElement>(".el-sub-menu");
  }
  target?.focus();
}
</script>

<template>
  <el-menu
    ref="menuRef"
    class="va-menu"
    router
    :default-active="activeMenuPath"
    :collapse="collapsed"
    :unique-opened="false"
    :collapse-transition="false"
    @open="onMenuOpen"
    @close="onMenuClose"
    @select="emit('navigate')"
    @keydown.capture="navigateWithKeys"
  >
    <LayoutSidebarItem
      v-for="item in data"
      :key="item.id"
      :item="item"
      :active-path="activeMenuPath"
    />
  </el-menu>
</template>
