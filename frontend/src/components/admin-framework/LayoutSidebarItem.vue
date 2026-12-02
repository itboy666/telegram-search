<!-- Adapted from youlaitech/vue3-element-admin LayoutSidebarItem.vue (MIT).
     Upstream revision and license: docs/vue3-element-admin-integration.md. -->
<script setup lang="ts">
import { computed } from "vue";
import type { AdminNavigationItem } from "../../lib/adminNavigation";
import { ArrowLeft } from "../../lib/icons";

defineOptions({ name: "LayoutSidebarItem", inheritAttrs: false });
const props = defineProps<{ item: AdminNavigationItem; activePath: string }>();
const showingChildren = computed(() => props.item.children ?? []);
const leafMenu = computed(() =>
  showingChildren.value.length === 0 ? props.item : undefined,
);
function activate(event: KeyboardEvent) {
  const row = event.currentTarget as HTMLElement;
  if (props.item.children)
    row.querySelector<HTMLElement>(":scope > .el-sub-menu__title")?.click();
  else row.click();
}
</script>

<template>
  <el-menu-item
    v-if="leafMenu && leafMenu.path"
    :index="leafMenu.path"
    tabindex="0"
    :aria-current="activePath === leafMenu.path ? 'page' : undefined"
    @keydown.enter.self.prevent="activate"
    @keydown.space.self.prevent="activate"
  >
    <el-icon aria-hidden="true"><component :is="leafMenu.icon" /></el-icon>
    <template #title
      ><span :title="leafMenu.label">{{ leafMenu.label }}</span></template
    >
  </el-menu-item>
  <el-sub-menu
    v-else
    :index="item.id"
    :data-path="item.id"
    tabindex="0"
    :expand-close-icon="ArrowLeft"
    :expand-open-icon="ArrowLeft"
    popper-class="va-menu-popper"
    :teleported="true"
    @keydown.enter.self.prevent="activate"
    @keydown.space.self.prevent="activate"
  >
    <template #title>
      <el-icon aria-hidden="true"><component :is="item.icon" /></el-icon>
      <span :title="item.label">{{ item.label }}</span>
    </template>
    <LayoutSidebarItem
      v-for="child in showingChildren"
      :key="child.id"
      :item="child"
      :active-path="activePath"
    />
  </el-sub-menu>
</template>
