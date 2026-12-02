<!-- Adapted from youlaitech/vue3-element-admin LayoutTagsView.vue (MIT). -->
<script setup lang="ts">
import { computed, nextTick, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { ElMessage, type ScrollbarInstance } from "element-plus";
import { Close, Expand, Refresh } from "../../lib/icons";
import type { AdminNavigationItem } from "../../lib/adminNavigation";
import { useTagsView, type TagView } from "./useTagsView";
const props = defineProps<{
  navigation: AdminNavigationItem[];
  identity: string | number;
}>();
const emit = defineEmits<{ refresh: [] }>();
const route = useRoute(),
  router = useRouter();
const currentPath = computed(() => route.path.replace(/\/+$/, ""));
const tags = useTagsView();
const { visitedViews } = tags;
const scrollbarRef = ref<ScrollbarInstance>();
const closing = ref(false);
const currentTag = computed(() =>
  visitedViews.value.find((tag) => tag.path === currentPath.value),
);
const allowedViews = computed(() => {
  const result: AdminNavigationItem[] = [];
  const walk = (items: AdminNavigationItem[]) =>
    items.forEach((item) =>
      item.children ? walk(item.children) : result.push(item),
    );
  walk(props.navigation);
  return result;
});
const fallbackPath = computed(
  () => allowedViews.value[0]?.path || "/admin/no-access",
);
function syncCurrentTag() {
  const allowed = new Set(allowedViews.value.map((item) => item.path!));
  tags.retainPermittedViews(allowed);
  const first = allowedViews.value[0];
  visitedViews.value.forEach((tag) => {
    tag.affix = tag.path === fallbackPath.value;
  });
  if (first?.path && !visitedViews.value.some((tag) => tag.path === first.path))
    tags.addVisitedView({
      path: first.path,
      fullPath: first.path,
      title: first.label,
      affix: true,
    });
  if (allowed.has(currentPath.value))
    tags.addVisitedView({
      path: currentPath.value,
      fullPath: route.fullPath,
      title: String(route.meta.title || "工作空间"),
      affix: currentPath.value === fallbackPath.value,
    });
  nextTick(() => {
    const container = scrollbarRef.value?.wrapRef;
    const active = container?.querySelector<HTMLElement>(".is-active");
    if (container && active) {
      const left = active.offsetLeft;
      if (left < container.scrollLeft) container.scrollLeft = left;
      else if (
        left + active.offsetWidth >
        container.scrollLeft + container.clientWidth
      )
        container.scrollLeft =
          left + active.offsetWidth - container.clientWidth;
    }
  });
}
async function navigateBeforeClose(fullPath: string) {
  const failure = await router.push(fullPath);
  if (failure) return false;
  // Route guards refresh access before committing the route. Let both
  // permission and route watchers settle before removing the old page.
  await nextTick();
  return true;
}
async function closeSelectedTag(tag: TagView) {
  if (tag.affix || closing.value) return;
  closing.value = true;
  try {
    if (currentPath.value === tag.path) {
      const remaining = visitedViews.value.filter(
        (view) => view.path !== tag.path,
      );
      if (
        !(await navigateBeforeClose(
          remaining.at(-1)?.fullPath || fallbackPath.value,
        ))
      )
        return;
    }
    tags.delVisitedView(tag);
  } catch {
    ElMessage.error("页面切换失败，请重试");
  } finally {
    closing.value = false;
  }
}
async function closeAllTags() {
  if (closing.value) return;
  closing.value = true;
  try {
    const fixed = visitedViews.value.filter((view) => view.affix);
    if (!fixed.some((view) => view.path === currentPath.value)) {
      if (
        !(await navigateBeforeClose(
          fixed.at(-1)?.fullPath || fallbackPath.value,
        ))
      )
        return;
    }
    tags.delAllVisitedViews();
  } catch {
    ElMessage.error("页面切换失败，请重试");
  } finally {
    closing.value = false;
  }
}
function handleActionCommand(command: string) {
  if (closing.value) return;
  const tag = currentTag.value;
  if (command === "refresh") {
    emit("refresh");
    return;
  }
  if (!tag) return;
  switch (command) {
    case "closeCurrent":
      closeSelectedTag(tag);
      break;
    case "closeOtherTags":
      tags.delOtherVisitedViews(tag);
      break;
    case "closeLeftTags":
      tags.delLeftViews(tag);
      break;
    case "closeRightTags":
      tags.delRightViews(tag);
      break;
    case "closeAllTags":
      closeAllTags();
      break;
  }
}
function handleScroll(event: WheelEvent) {
  const container = scrollbarRef.value?.wrapRef;
  if (
    !container ||
    container.scrollWidth <= container.clientWidth ||
    Math.abs(event.deltaX) >= Math.abs(event.deltaY)
  )
    return;
  event.preventDefault();
  scrollbarRef.value?.setScrollLeft(container.scrollLeft + event.deltaY);
}
watch(
  () => props.identity,
  () => {
    visitedViews.value = [];
    syncCurrentTag();
  },
);
watch([() => route.fullPath, allowedViews], syncCurrentTag, {
  immediate: true,
});
</script>

<template>
  <div class="va-tabs">
    <el-scrollbar
      ref="scrollbarRef"
      class="va-tabs__scroll"
      @wheel="handleScroll"
    >
      <nav class="va-tabs__list" aria-label="已打开的页面">
        <div
          v-for="tag in visitedViews"
          :key="tag.path"
          class="va-tabs__item"
          :class="{
            'is-active': tag.path === currentPath,
            'is-affix': tag.affix,
          }"
          @auxclick.middle.prevent="closeSelectedTag(tag)"
        >
          <router-link
            :to="tag.fullPath"
            :aria-current="tag.path === currentPath ? 'page' : undefined"
            class="va-tabs__link"
            >{{ tag.title }}</router-link
          >
          <button
            v-if="!tag.affix"
            type="button"
            class="va-tabs__close"
            :aria-label="`关闭${tag.title}页签`"
            :disabled="closing"
            @click="closeSelectedTag(tag)"
          >
            <el-icon aria-hidden="true"><Close /></el-icon>
          </button>
        </div>
      </nav>
    </el-scrollbar>
    <div class="va-tabs__actions">
      <button
        type="button"
        class="va-icon-button"
        aria-label="刷新当前页面"
        title="刷新当前页面"
        @click="emit('refresh')"
      >
        <el-icon aria-hidden="true"><Refresh /></el-icon>
      </button>
      <el-dropdown trigger="click" @command="handleActionCommand">
        <button
          type="button"
          class="va-icon-button"
          aria-label="页签操作"
          title="页签操作"
        >
          <el-icon aria-hidden="true"><Expand /></el-icon>
        </button>
        <template #dropdown>
          <el-dropdown-menu>
            <el-dropdown-item command="refresh">刷新当前</el-dropdown-item>
            <el-dropdown-item
              v-if="currentTag && !currentTag.affix"
              command="closeCurrent"
              >关闭当前</el-dropdown-item
            >
            <el-dropdown-item divided command="closeOtherTags"
              >关闭其他</el-dropdown-item
            >
            <el-dropdown-item command="closeLeftTags"
              >关闭左侧</el-dropdown-item
            >
            <el-dropdown-item command="closeRightTags"
              >关闭右侧</el-dropdown-item
            >
            <el-dropdown-item divided command="closeAllTags"
              >关闭所有</el-dropdown-item
            >
          </el-dropdown-menu>
        </template>
      </el-dropdown>
    </div>
  </div>
</template>
