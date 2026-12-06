<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from "vue";
import { useRoute } from "vue-router";
import { ElMessage, ElMessageBox } from "element-plus";
import type { TableInstance } from "element-plus";
import { Plus, Search, Refresh } from "../lib/icons";
import { api, query, types, statuses, dateTime, ApiError } from "../lib/api";
import { useLoad } from "../lib/load";
import LoadError from "../components/LoadError.vue";
import ResourceForm from "../components/ResourceForm.vue";
import AdminIdColumn from "../components/AdminIdColumn.vue";
import AdminRowActions from "../components/AdminRowActions.vue";
import AdminRecordDetails from "../components/AdminRecordDetails.vue";
import { useAuth } from "../lib/auth";
const auth = useAuth();
const filters = reactive({
    id: "",
    q: "",
    type: "",
    status: "",
    category_id: "",
    page: 1,
    page_size: 12,
  }),
  categories = ref<any[]>([]),
  route = useRoute();
const { data, loading, error, load } = useLoad({ items: [], total: 0 }, () =>
  api("/admin/api/resources?" + query(filters)),
);
const drawer = ref(false),
  details = ref<Record<string, any> | null>(null),
  busy = ref(false),
  saving = ref(false),
  editId = ref<number>(),
  form = reactive<Record<string, any>>({}),
  formError = ref(""),
  fields = ref<Record<string, string>>({});

type ResourceRow = { id: number; url?: string; status?: string; type?: string };
type BulkAction = "archive" | "delete";
const table = ref<TableInstance>();
const selected = ref<ResourceRow[]>([]);
const refreshProgress = ref<{ completed: number; total: number }>();
const refreshResult = ref<{
  updated: number;
  unchanged: number;
  failures: { id: number; message: string }[];
}>();
const canRefreshMetadata = computed(
  () =>
    auth.can("resources.update") &&
    auth.readField("resources", "url") &&
    ["title", "description", "members"].some(
      (field) =>
        auth.readField("resources", field) &&
        auth.writeField("resources", field),
    ),
);
const canRefreshType = computed(
  () =>
    auth.can("resources.update") &&
    auth.readField("resources", "url") &&
    auth.readField("resources", "type") &&
    auth.writeField("resources", "type"),
);
const canRefresh = computed(
  () => canRefreshMetadata.value || canRefreshType.value,
);
const canArchive = computed(
  () => auth.can("resources.archive") && auth.writeField("resources", "status"),
);
const canDelete = computed(() => auth.can("resources.delete"));
const showBulk = computed(
  () => canRefresh.value || canArchive.value || canDelete.value,
);
const refreshable = computed(() => selected.value.filter(canRefreshRow));
const bulkDisabled = computed(
  () => busy.value || loading.value || !!error.value,
);

function canRefreshRow(row: ResourceRow) {
  return (
    (canRefreshMetadata.value ||
      (canRefreshType.value && row.type === "other")) &&
    row.type !== "website" &&
    /^https:\/\/t\.me\/[A-Za-z0-9_]{4,32}(?:\/[1-9]\d*)?$/.test(row.url || "")
  );
}

watch(loading, (active) => {
  if (!active) return;
  table.value?.clearSelection();
  selected.value = [];
});

async function reloadPage() {
  await load();
  if (error.value) return;
  const lastPage = Math.max(
    1,
    Math.ceil(Number(data.value.total) / filters.page_size),
  );
  if (filters.page > lastPage) {
    filters.page = lastPage;
    await load();
  }
}

async function bulkAction(action: BulkAction) {
  if (bulkDisabled.value || selected.value.length === 0) return;
  const ids = selected.value.map((row) => row.id);
  const removing = action === "delete";
  const label = removing ? "批量删除" : "批量归档";
  const message = removing
    ? `确认永久删除 ${ids.length} 条资源？相关收藏将同时清除。已封禁、已失效或有关联收录历史的资源会使整批取消。`
    : `确认归档 ${ids.length} 条资源？归档后可以重新发布。若选中已封禁或已失效的资源，整批不会归档。`;
  busy.value = true;
  try {
    await ElMessageBox.confirm(message, label, {
      confirmButtonText: `确认${label}`,
      confirmButtonType: removing ? "danger" : "primary",
      cancelButtonText: "取消",
      type: "warning",
      closeOnClickModal: false,
      autofocus: !removing,
    });
    const { count } = await api<{ count: number }>(
      "/admin/api/resources/batch",
      { action, ids },
    );
    refreshResult.value = undefined;
    ElMessage.success(`${removing ? "已删除" : "已归档"} ${count} 条资源`);
    await reloadPage();
  } catch (e) {
    if (e instanceof Error) ElMessage.error(e.message);
  } finally {
    busy.value = false;
  }
}

async function refreshResources(rows: ResourceRow[]) {
  if (bulkDisabled.value) return;
  const targets = rows.filter(canRefreshRow);
  if (!targets.length) return;
  busy.value = true;
  refreshResult.value = undefined;
  refreshProgress.value = { completed: 0, total: targets.length };
  const result = {
    updated: 0,
    unchanged: 0,
    failures: [] as { id: number; message: string }[],
  };
  let next = 0;
  async function refreshNext() {
    while (next < targets.length) {
      const { id } = targets[next++];
      try {
        const { updated } = await api<{ updated: boolean }>(
          `/admin/api/resources/${id}/refresh`,
          {},
        );
        if (updated) result.updated++;
        else result.unchanged++;
      } catch (e) {
        result.failures.push({ id, message: (e as Error).message });
      } finally {
        if (refreshProgress.value) refreshProgress.value.completed++;
      }
    }
  }
  try {
    await Promise.all(
      Array.from({ length: Math.min(2, targets.length) }, refreshNext),
    );
    result.failures.sort((a, b) => a.id - b.id);
    refreshResult.value = result;
    if (result.updated) await reloadPage();
  } finally {
    refreshProgress.value = undefined;
    busy.value = false;
  }
}

async function edit(r?: any) {
  if (r) {
    busy.value = true;
    try {
      r = await api(`/admin/api/resources/${r.id}`);
    } catch (e) {
      ElMessage.error((e as Error).message);
      return;
    } finally {
      busy.value = false;
    }
  }
  editId.value = r?.id;
  Object.keys(form).forEach((k) => delete form[k]);
  Object.assign(
    form,
    r
      ? {
          ...r,
          category_id: r.category_id ? Number(r.category_id) : undefined,
          featured: Number(r.featured),
          members: r.members === null ? undefined : Number(r.members),
        }
      : {
          title: "",
          url: "",
          type: "channel",
          status: "published",
          status_reason: "",
          category_id: undefined,
          description: "",
          tags: "",
          featured: 0,
          members: undefined,
        },
  );
  fields.value = {};
  formError.value = "";
  drawer.value = true;
}
async function save() {
  saving.value = true;
  formError.value = "";
  fields.value = {};
  try {
    await api(
      "/admin/api/resources" + (editId.value ? "/" + editId.value : ""),
      auth.writable("resources", {
        ...form,
        members: form.members ?? null,
        category_id: form.category_id ?? null,
      }),
    );
    drawer.value = false;
    ElMessage.success("资源已保存");
    await load();
  } catch (e) {
    formError.value = (e as Error).message;
    if (e instanceof ApiError) fields.value = e.fields;
  } finally {
    saving.value = false;
  }
}
async function archive(r: any) {
  if (busy.value) return;
  try {
    await ElMessageBox.confirm(
      `归档「${r.title}」后，网站和机器人将不再展示。你可以随时重新发布。`,
      "归档资源",
      {
        confirmButtonText: "确认归档",
        cancelButtonText: "取消",
        type: "warning",
      },
    );
    busy.value = true;
    await api(`/admin/api/resources/${r.id}/archive`, {});
    ElMessage.success("已归档");
    await load();
  } catch (e) {
    if (e instanceof Error) ElMessage.error(e.message);
  } finally {
    busy.value = false;
  }
}
async function view(row: any) {
  busy.value = true;
  try {
    details.value = await api(`/admin/api/resources/${row.id}`);
  } catch (e) {
    ElMessage.error((e as Error).message);
  } finally {
    busy.value = false;
  }
}
function rowActions(row: any) {
  const actions = [];
  if (canRefreshRow(row))
    actions.push({ command: "refresh", label: "一键更新" });
  if (canArchive.value && row.status !== "archived")
    actions.push({ command: "archive", label: "归档资源" });
  if (auth.can("resources.delete"))
    actions.push({ command: "delete", label: "删除资源", danger: true });
  return actions;
}
function handleRowAction(command: string, row: ResourceRow) {
  if (command === "refresh") return refreshResources([row]);
  if (command === "archive") return archive(row);
  if (command === "delete") return remove(row);
}
async function remove(row: any) {
  if (busy.value) return;
  try {
    await ElMessageBox.confirm(
      `确认永久删除资源 #${row.id}「${row.title || "未显示名称"}」？相关收藏将同时清除，删除后无法恢复。已封禁、已失效或有关联收录历史的资源不能删除。`,
      "删除资源",
      {
        confirmButtonText: "确认删除",
        cancelButtonText: "取消",
        type: "warning",
      },
    );
    busy.value = true;
    await api(`/admin/api/resources/${row.id}`, {}, "DELETE");
    if (data.value.items.length === 1 && filters.page > 1) filters.page--;
    ElMessage.success("资源已删除");
    await load();
  } catch (e) {
    if (e instanceof Error) ElMessage.error(e.message);
  } finally {
    busy.value = false;
  }
}
function search() {
  filters.page = 1;
  load();
}
function reset() {
  Object.assign(filters, {
    id: "",
    q: "",
    type: "",
    status: "",
    category_id: "",
    page: 1,
  });
  load();
}
onMounted(async () => {
  try {
    if (auth.readField("resources", "category_id"))
      categories.value = await api("/admin/api/lookups/categories");
  } catch (e) {
    ElMessage.error((e as Error).message);
  }
  load();
  if (route.query.create && auth.can("resources.create")) edit();
});
</script>
<template>
  <div>
    <div class="page-heading">
      <div>
        <span class="eyebrow">RESOURCE LIBRARY</span>
        <h1>资源管理</h1>
        <p>让每一份内容清晰归位，连接更多有价值的发现。</p>
      </div>
      <el-button
        v-if="auth.can('resources.create')"
        type="primary"
        :icon="Plus"
        @click="edit()"
        >添加资源</el-button
      >
    </div>
    <LoadError :message="error" @retry="load" />
    <section class="panel table-panel">
      <form class="filter-bar resource-filters" @submit.prevent="search">
        <el-input
          v-model="filters.id"
          class="id-filter"
          inputmode="numeric"
          placeholder="精确编号"
          aria-label="数据库 ID"
          clearable
          ><template #prepend>ID</template></el-input
        >
        <el-input
          v-if="
            ['title', 'description', 'tags', 'url'].some((field) =>
              auth.readField('resources', field),
            )
          "
          v-model="filters.q"
          placeholder="搜索名称、链接或关键词"
          aria-label="搜索资源"
          :prefix-icon="Search"
          clearable
          class="search-input"
        /><el-select
          v-if="auth.readField('resources', 'type')"
          v-model="filters.type"
          placeholder="全部类型"
          aria-label="资源类型"
          clearable
          @change="search"
          ><el-option
            v-for="(name, key) in types"
            :key="key"
            :label="name"
            :value="key" /></el-select
        ><el-select
          v-if="auth.readField('resources', 'status')"
          v-model="filters.status"
          placeholder="全部状态"
          aria-label="发布状态"
          clearable
          @change="search"
          ><el-option
            v-for="key in [
              'published',
              'hidden',
              'archived',
              'blocked',
              'invalid',
            ]"
            :key="key"
            :label="statuses[key]"
            :value="key" /></el-select
        ><el-select
          v-if="auth.readField('resources', 'category_id')"
          v-model="filters.category_id"
          placeholder="全部分类"
          aria-label="资源分类"
          class="category-filter"
          clearable
          @change="search"
          ><el-option
            v-for="c in categories"
            :key="c.id"
            :label="c.name"
            :value="c.id" /></el-select
        ><el-button native-type="submit" :icon="Search">搜索</el-button
        ><el-button :icon="Refresh" @click="reset">重置</el-button>
      </form>
      <div class="table-summary">
        <strong
          >全部资源 <span>{{ data.total }}</span></strong
        ><span>管理已发布、下架与归档的内容</span>
      </div>
      <div v-if="showBulk" class="resource-bulk">
        <span role="status">
          <template v-if="refreshProgress">
            正在更新 {{ refreshProgress.completed }} /
            {{ refreshProgress.total }} 条资源
          </template>
          <template v-else>已选择 {{ selected.length }} 条资源</template>
        </span>
        <div class="resource-bulk-actions">
          <el-button
            v-if="canRefresh"
            :icon="Refresh"
            type="primary"
            plain
            :loading="!!refreshProgress"
            :disabled="bulkDisabled || !refreshable.length"
            @click="refreshResources(selected)"
            >一键更新<span v-if="refreshable.length"
              >（{{ refreshable.length }}）</span
            ></el-button
          >
          <el-button
            v-if="canArchive"
            :disabled="bulkDisabled || !selected.length"
            @click="bulkAction('archive')"
            >批量归档</el-button
          >
          <el-button
            v-if="canDelete"
            type="danger"
            plain
            :disabled="bulkDisabled || !selected.length"
            @click="bulkAction('delete')"
            >批量删除</el-button
          >
        </div>
      </div>
      <div v-if="refreshResult" class="resource-refresh-result" role="status">
        <p>
          更新 {{ refreshResult.updated }} 条，无变化
          {{ refreshResult.unchanged }} 条， 失败
          {{ refreshResult.failures.length }} 条。
        </p>
        <ul v-if="refreshResult.failures.length">
          <li v-for="item in refreshResult.failures" :key="item.id">
            #{{ item.id }} {{ item.message }}
          </li>
        </ul>
      </div>
      <el-table
        ref="table"
        v-loading="loading"
        :data="data.items"
        row-key="id"
        empty-text="没有匹配的资源，试试调整筛选条件"
        class="admin-selectable-table"
        @selection-change="selected = $event"
        ><el-table-column
          v-if="showBulk"
          type="selection"
          width="52"
          :selectable="() => !bulkDisabled" /><AdminIdColumn /><el-table-column
          label="资源信息"
          min-width="260"
          ><template #default="{ row }"
            ><div class="resource-cell">
              <span class="resource-avatar">{{
                Array.from(row.title || "")[0] || "#"
              }}</span>
              <div>
                <strong>{{ row.title || `资源 #${row.id}` }}</strong><a
                  v-if="row.url"
                  :href="row.url"
                  target="_blank"
                  rel="noopener noreferrer"
                  >{{ row.url }}</a
                >
              </div>
            </div></template
          ></el-table-column
        ><el-table-column
          v-if="auth.readField('resources', 'type')"
          label="类型"
          width="96"
          ><template #default="{ row }"
            ><span class="type-chip">{{ types[row.type] }}</span></template
          ></el-table-column
        ><el-table-column
          v-if="auth.readField('resources', 'category_id')"
          prop="category_name"
          label="分类"
          min-width="110"
          ><template #default="{ row }">{{
            row.category_name || "未分类"
          }}</template></el-table-column
        ><el-table-column
          v-if="auth.readField('resources', 'status')"
          label="状态"
          width="100"
          ><template #default="{ row }"
            ><span class="status-dot" :class="row.status"></span
            >{{ statuses[row.status] }}</template
          ></el-table-column
        ><el-table-column
          v-if="auth.readField('resources', 'updated_at')"
          label="更新时间"
          min-width="155"
          ><template #default="{ row }"
            ><span class="muted">{{ dateTime(row.updated_at) }}</span></template
          ></el-table-column
        ><el-table-column
          label="操作"
          width="192"
          class-name="record-actions-column"
          ><template #default="{ row }"
            ><AdminRowActions
              :editable="auth.can('resources.update')"
              :busy="busy"
              :actions="rowActions(row)"
              @view="view(row)"
              @edit="edit(row)"
              @action="
                handleRowAction($event, row)
              " /></template></el-table-column
      ></el-table>
      <div class="pagination">
        <span>共 {{ data.total }} 条资源</span
        ><el-pagination
          v-model:current-page="filters.page"
          :total="data.total"
          :page-size="filters.page_size"
          layout="prev, pager, next"
          :pager-count="5"
          background
          @current-change="load"
        />
      </div>
    </section>
    <el-drawer
      v-model="drawer"
      :title="editId ? `编辑资源 #${editId}` : '添加资源'"
      size="560px"
      class="form-drawer"
      :close-on-click-modal="false"
      ><div v-if="formError" class="form-alert" role="alert">
        {{ formError }}
      </div>
      <ResourceForm
        :model="form"
        :categories="categories"
        :errors="fields"
        admin
      /><template #footer
        ><el-button @click="drawer = false">取消</el-button
        ><el-button type="primary" :loading="saving" @click="save"
          >保存资源</el-button
        ></template
      ></el-drawer
    >
    <AdminRecordDetails
      :record="details"
      :title="`资源详情 #${details?.id || ''}`"
      @close="details = null"
    />
  </div>
</template>
<style scoped>
.resource-bulk {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 16px;
  padding: 12px 20px;
  border-bottom: 1px solid var(--line);
  color: var(--muted);
}
.resource-bulk-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}
.resource-bulk-actions :deep(.el-button) {
  min-height: 44px;
  margin-left: 0;
}
.resource-refresh-result {
  padding: 12px 20px;
  border-bottom: 1px solid var(--line);
  color: var(--muted);
}
.resource-refresh-result p {
  margin: 0;
}
.resource-refresh-result ul {
  margin: 8px 0 0;
  padding-inline-start: 20px;
  overflow-wrap: anywhere;
}
</style>
