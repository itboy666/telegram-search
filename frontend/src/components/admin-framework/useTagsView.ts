/**
 * Adapted from youlaitech/vue3-element-admin src/stores/tags-view.ts (MIT).
 * Local lifetime intentionally follows AdminLayout; no account data is persisted.
 */
import { ref } from "vue";
export interface TagView {
  title: string;
  path: string;
  fullPath: string;
  affix?: boolean;
}
export function useTagsView() {
  const visitedViews = ref<TagView[]>([]);
  function addVisitedView(view: TagView) {
    if (!view.path.startsWith("/admin") || view.path === "/admin/login") return;
    const existing = visitedViews.value.find((v) => v.path === view.path);
    if (existing) {
      Object.assign(existing, view);
      return;
    }
    if (view.affix) visitedViews.value.unshift(view);
    else visitedViews.value.push(view);
    if (visitedViews.value.length > 24) {
      const oldest = visitedViews.value.findIndex(
        (v) => !v.affix && v.path !== view.path,
      );
      if (oldest !== -1) visitedViews.value.splice(oldest, 1);
    }
  }
  function delVisitedView(view: TagView) {
    visitedViews.value = visitedViews.value.filter(
      (v) => v.affix || v.path !== view.path,
    );
  }
  function delOtherVisitedViews(view: TagView) {
    visitedViews.value = visitedViews.value.filter(
      (v) => v.affix || v.path === view.path,
    );
  }
  function delLeftViews(view: TagView) {
    const currIndex = visitedViews.value.findIndex((v) => v.path === view.path);
    if (currIndex === -1) return;
    visitedViews.value = visitedViews.value.filter(
      (item, index) => index >= currIndex || item.affix,
    );
  }
  function delRightViews(view: TagView) {
    const currIndex = visitedViews.value.findIndex((v) => v.path === view.path);
    if (currIndex === -1) return;
    visitedViews.value = visitedViews.value.filter(
      (item, index) => index <= currIndex || item.affix,
    );
  }
  function delAllVisitedViews() {
    visitedViews.value = visitedViews.value.filter((tag) => tag.affix);
  }
  function retainPermittedViews(paths: Set<string>) {
    visitedViews.value = visitedViews.value.filter((tag) =>
      paths.has(tag.path),
    );
  }
  return {
    visitedViews,
    addVisitedView,
    delVisitedView,
    delOtherVisitedViews,
    delLeftViews,
    delRightViews,
    delAllVisitedViews,
    retainPermittedViews,
  };
}
