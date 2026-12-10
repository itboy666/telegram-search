<script setup lang="ts">
import { computed, ref, watch } from "vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { api, ApiError, dateTime } from "../lib/api";
import { useAuth } from "../lib/auth";
import { useLoad } from "../lib/load";
import AdminIdColumn from "./AdminIdColumn.vue";
import IosIcon from "./IosIcon.vue";
import LoadError from "./LoadError.vue";

type Mode = "announcements" | "replies";
type RecordItem = Record<string, string | number | boolean | null | undefined>;
type RuleList = {
  items: RecordItem[];
  total: number;
  limit?: number;
  enabled?: number | boolean;
};
type EditorFields = Partial<{
  title: string;
  content: string;
  enabled: number;
  schedule_type: string;
  interval_minutes: number | null;
  daily_time: string;
  keyword: string;
  match_mode: string;
}>;

const props = defineProps<{ groupId: number; groupTitle: string }>();
const emit = defineEmits<{ closed: []; changed: [] }>();
const auth = useAuth();
const modes = {
  announcements: {
    module: "group_announcements",
    title: "定时群发",
    singular: "群发任务",
    switch: "announcements_enabled",
    icon: "clock",
    fields: {
      title: "",
      content: "",
      enabled: 1,
      schedule_type: "interval",
      interval_minutes: 60,
      daily_time: "09:00",
    },
  },
  replies: {
    module: "group_replies",
    title: "关键词回复",
    singular: "回复规则",
    switch: "keyword_replies_enabled",
    icon: "article",
    fields: { keyword: "", content: "", enabled: 1, match_mode: "fuzzy" },
  },
} as const;
const availableModes = computed(() =>
  (Object.keys(modes) as Mode[]).filter((mode) =>
    auth.can(`${modes[mode].module}.read`),
  ),
);
const mode = ref<Mode>(availableModes.value[0] || "announcements");
const isSchedule = computed(() => mode.value === "announcements");
const config = computed(() => modes[mode.value]);
const groupPath = computed(() => `/admin/api/bot-groups/${props.groupId}`);
const listPath = computed(() => `${groupPath.value}/${mode.value}`);
const read = (field: string) => auth.readField(config.value.module, field);
const write = (field: string) =>
  read(field) && auth.writeField(config.value.module, field);
const can = (action: string) => auth.can(`${config.value.module}.${action}`);
const canCreate = computed(
  () =>
    can("create") &&
    write("content") &&
    write(isSchedule.value ? "title" : "keyword"),
);
const canEdit = computed(
  () => can("update") && Object.keys(config.value.fields).some(write),
);
const canToggle = computed(
  () =>
    auth.can("bot_groups.update") &&
    auth.readField("bot_groups", config.value.switch) &&
    auth.writeField("bot_groups", config.value.switch),
);
const open = ref(true);
const editor = ref(false);
const jobId = ref<number>();
const form = ref<EditorFields>({});
const baseline = ref<EditorFields>({});
const saving = ref(false);
const mutating = ref(false);
const saveError = ref("");
const fieldErrors = ref<Record<string, string>>({});
const { data, loading, error, load } = useLoad<RuleList | null>(null, () =>
  api(listPath.value),
);
const quota = computed(() => {
  if (!isSchedule.value) return 100;
  return read("quota_limit") && data.value?.limit != null
    ? Number(data.value.limit)
    : undefined;
});
const atCapacity = computed(
  () =>
    data.value != null &&
    quota.value != null &&
    Number(data.value.total) >= quota.value,
);
const enabled = computed(() => Number(data.value?.enabled) === 1);

watch(
  [mode, () => props.groupId],
  () => {
    editor.value = false;
    data.value = null;
    void load();
  },
  { immediate: true },
);

function edit(row?: RecordItem) {
  jobId.value = row ? Number(row.id) : undefined;
  const fields: RecordItem = {};
  for (const [key, fallback] of Object.entries(config.value.fields)) {
    if (!read(key) || (row && !Object.hasOwn(row, key))) continue;
    const value = row ? row[key] : fallback;
    fields[key] =
      value != null && ["enabled", "interval_minutes"].includes(key)
        ? Number(value)
        : value;
  }
  form.value = fields as EditorFields;
  baseline.value = { ...form.value };
  saveError.value = "";
  fieldErrors.value = {};
  editor.value = true;
}

async function save() {
  if (saving.value || !can(jobId.value ? "update" : "create")) return;
  fieldErrors.value = {};
  saveError.value = "";
  const values = Object.fromEntries(
    Object.entries(form.value).filter(([key, value]) => {
      if (!write(key)) return false;
      const timingChanged =
        form.value.schedule_type !== baseline.value.schedule_type &&
        ["daily_time", "interval_minutes"].includes(key);
      if (
        jobId.value &&
        value === baseline.value[key as keyof EditorFields] &&
        !timingChanged
      )
        return false;
      if (key === "daily_time") return showScheduleField("daily");
      if (key === "interval_minutes") return showScheduleField("interval");
      return true;
    }),
  );
  if (!Object.keys(values).length) {
    editor.value = false;
    return;
  }
  const endpoint = jobId.value
    ? `${listPath.value}/${jobId.value}`
    : listPath.value;
  const noun = config.value.singular;
  saving.value = true;
  try {
    await api(endpoint, values);
    ElMessage.success(`${noun}已保存`);
    editor.value = false;
    await load();
  } catch (e) {
    saveError.value = (e as Error).message;
    if (e instanceof ApiError) fieldErrors.value = e.fields;
  } finally {
    saving.value = false;
  }
}

async function toggle(value: string | number | boolean) {
  if (!canToggle.value || mutating.value) return;
  mutating.value = true;
  try {
    await api(groupPath.value, { [config.value.switch]: value ? 1 : 0 });
    ElMessage.success(`${config.value.title}已${value ? "开启" : "关闭"}`);
    emit("changed");
    await load();
  } catch (e) {
    ElMessage.error((e as Error).message);
  } finally {
    mutating.value = false;
  }
}

async function remove(row: RecordItem) {
  if (mutating.value || !can("delete")) return;
  const id = Number(row.id);
  const noun = config.value.singular;
  const endpoint = `${listPath.value}/${id}`;
  mutating.value = true;
  try {
    try {
      await ElMessageBox.confirm(`确定删除${noun} #${id}？`, `删除${noun}`, {
        type: "warning",
        confirmButtonText: "删除",
        cancelButtonText: "取消",
      });
    } catch {
      return;
    }
    await api(endpoint, undefined, "DELETE");
    ElMessage.success(`${noun}已删除`);
    await load();
  } catch (e) {
    ElMessage.error((e as Error).message);
  } finally {
    mutating.value = false;
  }
}

function scheduleText(row: RecordItem) {
  if (row.schedule_type === "daily")
    return row.daily_time ? `每天 ${row.daily_time}` : "每天固定时间";
  return row.interval_minutes ? `每 ${row.interval_minutes} 分钟` : "固定间隔";
}

function showScheduleField(kind: "interval" | "daily") {
  if (form.value.schedule_type != null)
    return form.value.schedule_type === kind;
  return jobId.value != null || kind === "interval";
}
</script>

<template>
  <el-drawer
    v-model="open"
    title="群组自动化"
    size="min(960px, 100vw)"
    :close-on-click-modal="false"
    :close-on-press-escape="!mutating && !saving"
    :show-close="!mutating && !saving"
    @closed="emit('closed')"
  >
    <div class="automation-group">
      <span class="automation-icon"><IosIcon name="group" /></span>
      <div>
        <h2>{{ groupTitle || `群组 #${groupId}` }}</h2>
        <p>关闭群搜索后，已开启的群管自动化仍可运行。</p>
      </div>
    </div>
    <el-segmented
      v-if="availableModes.length > 1"
      v-model="mode"
      :disabled="mutating || saving || editor"
      :options="
        availableModes.map((key) => ({ label: modes[key].title, value: key }))
      "
      aria-label="群组自动化功能"
      class="automation-tabs"
    />
    <section class="automation-panel" :aria-label="config.title">
      <div class="automation-heading">
        <div class="automation-description">
          <span class="automation-icon"><IosIcon :name="config.icon" /></span>
          <div>
            <h3>{{ config.title }}</h3>
            <p v-if="isSchedule">
              按固定间隔或每天指定时间发送消息，时间以北京时间为准。
            </p>
            <p v-else>默认匹配消息中包含的关键词，命中后引用原消息回复。</p>
          </div>
        </div>
        <el-switch
          v-if="
            data?.enabled != null && auth.readField('bot_groups', config.switch)
          "
          :model-value="enabled"
          :loading="mutating"
          :disabled="!canToggle || loading"
          :aria-label="`开启本群${config.title}`"
          @change="toggle"
        />
      </div>
      <LoadError v-if="error" :message="error" @retry="load" />
      <template v-else>
        <div class="automation-toolbar">
          <div class="automation-count">
            <span v-if="data"
              >已配置 {{ data.total
              }}<template v-if="quota != null"> / {{ quota }}</template>
              条</span
            >
            <el-tag v-if="atCapacity" type="info" effect="plain" size="small"
              >额度已满</el-tag
            >
          </div>
          <button
            class="automation-refresh"
            type="button"
            :disabled="loading || mutating"
            aria-label="刷新列表"
            @click="load"
          >
            <IosIcon name="refresh" />
          </button>
          <el-button
            v-if="canCreate"
            type="primary"
            :disabled="!data || atCapacity || loading || mutating"
            @click="edit()"
            >新增{{ config.singular }}</el-button
          >
        </div>
        <el-table
          v-loading="loading"
          :data="data?.items || []"
          :empty-text="loading ? '正在加载' : `还没有${config.singular}`"
        >
          <AdminIdColumn />
          <el-table-column
            v-if="isSchedule && read('title')"
            prop="title"
            label="任务名称"
            min-width="130"
            show-overflow-tooltip
          />
          <el-table-column
            v-if="!isSchedule && read('keyword')"
            prop="keyword"
            label="关键词"
            min-width="136"
            show-overflow-tooltip
          />
          <el-table-column
            v-if="isSchedule && read('schedule_type')"
            label="发送计划"
            min-width="124"
          >
            <template #default="{ row }">{{ scheduleText(row) }}</template>
          </el-table-column>
          <el-table-column
            v-if="!isSchedule && read('match_mode')"
            label="匹配方式"
            width="104"
          >
            <template #default="{ row }">{{
              row.match_mode === "exact" ? "精准匹配" : "模糊匹配"
            }}</template>
          </el-table-column>
          <el-table-column
            v-if="read('content')"
            prop="content"
            :label="isSchedule ? '消息内容' : '回复内容'"
            min-width="180"
            show-overflow-tooltip
          />
          <el-table-column v-if="read('enabled')" label="状态" width="86">
            <template #default="{ row }">
              <el-tag
                :type="Number(row.enabled) === 1 ? 'success' : 'info'"
                effect="plain"
                size="small"
              >
                {{ Number(row.enabled) === 1 ? "启用" : "停用" }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column
            v-if="isSchedule && read('next_run_at')"
            label="下次发送"
            min-width="160"
            show-overflow-tooltip
          >
            <template #default="{ row }">{{
              data?.enabled === false ||
              data?.enabled === 0 ||
              Number(row.enabled) === 0
                ? "已暂停"
                : dateTime(row.next_run_at)
            }}</template>
          </el-table-column>
          <el-table-column
            v-if="isSchedule && read('last_sent_at')"
            label="最近发送"
            min-width="160"
          >
            <template #default="{ row }">{{
              dateTime(row.last_sent_at)
            }}</template>
          </el-table-column>
          <el-table-column
            v-if="isSchedule && read('last_error')"
            label="发送异常"
            min-width="154"
            show-overflow-tooltip
          >
            <template #default="{ row }">{{ row.last_error || "—" }}</template>
          </el-table-column>
          <el-table-column
            v-if="!isSchedule && read('hit_count')"
            prop="hit_count"
            label="回复次数"
            width="100"
          />
          <el-table-column
            v-if="canEdit || can('delete')"
            label="操作"
            :width="canEdit && can('delete') ? 114 : 74"
            fixed="right"
          >
            <template #default="{ row }">
              <div class="automation-row-actions">
                <el-button
                  v-if="canEdit"
                  type="primary"
                  link
                  :disabled="mutating"
                  @click="edit(row)"
                  >编辑</el-button
                >
                <el-button
                  v-if="can('delete')"
                  type="danger"
                  link
                  :disabled="mutating"
                  @click="remove(row)"
                  >删除</el-button
                >
              </div>
            </template>
          </el-table-column>
        </el-table>
      </template>
    </section>
    <el-dialog
      v-model="editor"
      append-to-body
      width="min(500px, calc(100vw - 32px))"
      :title="`${jobId ? '编辑' : '新增'}${config.singular}${jobId ? ` #${jobId}` : ''}`"
      :close-on-click-modal="false"
      :close-on-press-escape="!saving"
      :show-close="!saving"
    >
      <el-alert
        v-if="saveError"
        :title="saveError"
        type="error"
        :closable="false"
        show-icon
        class="automation-error"
      />
      <el-form label-position="top" :disabled="saving" @submit.prevent="save">
        <el-form-item
          v-if="isSchedule && read('title')"
          label="任务名称"
          :error="fieldErrors.title"
          required
        >
          <el-input
            v-model="form.title"
            :disabled="!write('title')"
            maxlength="80"
            placeholder="例如 每日群公告"
          />
        </el-form-item>
        <el-form-item
          v-if="!isSchedule && read('keyword')"
          label="触发关键词"
          :error="fieldErrors.keyword"
          required
        >
          <el-input
            v-model="form.keyword"
            :disabled="!write('keyword')"
            maxlength="100"
            placeholder="例如 购买流程"
          />
        </el-form-item>
        <div v-if="isSchedule" class="automation-form-grid">
          <el-form-item
            v-if="read('schedule_type')"
            label="发送计划"
            :error="fieldErrors.schedule_type"
          >
            <el-select
              v-model="form.schedule_type"
              :disabled="!write('schedule_type')"
            >
              <el-option label="固定间隔" value="interval" />
              <el-option label="每天固定时间" value="daily" />
            </el-select>
          </el-form-item>
          <el-form-item
            v-if="read('interval_minutes') && showScheduleField('interval')"
            label="间隔（分钟）"
            :error="fieldErrors.interval_minutes"
          >
            <el-input-number
              v-model="form.interval_minutes"
              :disabled="!write('interval_minutes')"
              :min="5"
              :max="10080"
              :precision="0"
              controls-position="right"
            />
          </el-form-item>
          <el-form-item
            v-if="read('daily_time') && showScheduleField('daily')"
            label="发送时间（北京时间）"
            :error="fieldErrors.daily_time"
          >
            <el-time-picker
              v-model="form.daily_time"
              :disabled="!write('daily_time')"
              value-format="HH:mm"
              format="HH:mm"
              :clearable="false"
            />
          </el-form-item>
        </div>
        <el-form-item
          v-if="!isSchedule && read('match_mode')"
          label="匹配方式"
          :error="fieldErrors.match_mode"
        >
          <el-select v-model="form.match_mode" :disabled="!write('match_mode')">
            <el-option label="模糊匹配 · 消息包含关键词" value="fuzzy" />
            <el-option label="精准匹配 · 整条消息相同" value="exact" />
          </el-select>
        </el-form-item>
        <el-form-item
          v-if="read('content')"
          :label="isSchedule ? '消息内容' : '回复内容'"
          :error="fieldErrors.content"
          required
        >
          <el-input
            v-model="form.content"
            :disabled="!write('content')"
            type="textarea"
            :rows="5"
            maxlength="3500"
            show-word-limit
            :placeholder="
              isSchedule
                ? '输入将发送到群里的消息'
                : '输入命中关键词后发送的回复'
            "
          />
        </el-form-item>
        <el-form-item
          v-if="read('enabled')"
          label="启用"
          :error="fieldErrors.enabled"
        >
          <el-switch
            v-model="form.enabled"
            :active-value="1"
            :inactive-value="0"
            :disabled="!write('enabled')"
          />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button :disabled="saving" @click="editor = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="save"
          >保存{{ config.singular }}</el-button
        >
      </template>
    </el-dialog>
  </el-drawer>
</template>

<style scoped>
.automation-group,
.automation-heading,
.automation-description,
.automation-toolbar,
.automation-count,
.automation-row-actions {
  display: flex;
  align-items: center;
  gap: 12px;
}
.automation-group {
  margin-bottom: 22px;
}
.automation-group h2,
.automation-description h3,
.automation-group p,
.automation-description p {
  margin: 0;
}
.automation-group p,
.automation-description p {
  margin-top: 5px;
  color: var(--el-text-color-secondary);
  font-size: 13px;
  line-height: 1.6;
}
.automation-icon {
  display: grid;
  width: 38px;
  height: 38px;
  flex: 0 0 38px;
  place-items: center;
  border-radius: 10px;
  background: var(--primary-soft);
  color: var(--primary);
}
.automation-icon :deep(.tg-ios-icon),
.automation-refresh :deep(.tg-ios-icon) {
  width: 19px;
  height: 19px;
}
.automation-tabs {
  margin-bottom: 16px;
}
.automation-panel {
  min-width: 0;
  border: 1px solid var(--line);
  border-radius: 12px;
}
.automation-panel :deep(.el-table) {
  border-radius: 0 0 12px 12px;
}
.automation-heading,
.automation-toolbar {
  padding: 15px 17px;
  border-bottom: 1px solid var(--line);
}
.automation-heading {
  justify-content: space-between;
}
.automation-count {
  flex: 1;
  flex-wrap: wrap;
  color: var(--el-text-color-secondary);
  font-size: 13px;
}
.automation-toolbar {
  flex-wrap: wrap;
}
.automation-refresh {
  display: grid;
  width: 34px;
  height: 34px;
  place-items: center;
  border: 1px solid var(--line);
  border-radius: 7px;
  color: var(--primary);
  background: transparent;
  cursor: pointer;
}
.automation-refresh:disabled {
  cursor: not-allowed;
  opacity: 0.45;
}
.automation-row-actions .el-button + .el-button {
  margin-left: 0;
}
.automation-error {
  margin-bottom: 14px;
}
.automation-form-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 16px;
}
.automation-form-grid :deep(.el-input-number),
.automation-form-grid :deep(.el-date-editor) {
  width: 100%;
}
@media (max-width: 560px) {
  .automation-form-grid {
    grid-template-columns: 1fr;
  }
  .automation-heading,
  .automation-toolbar {
    padding: 12px;
  }
  .automation-description .automation-icon {
    display: none;
  }
}
</style>
