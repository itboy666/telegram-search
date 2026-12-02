<script setup lang="ts">
import { computed, nextTick, ref } from "vue";
import type { DropdownInstance } from "element-plus";
import IosIcon from "./IosIcon.vue";
import { useTheme, type ThemeMode } from "../lib/theme";

const theme = useTheme();
const open = ref(false);
const trigger = ref<HTMLButtonElement>();
const dropdown = ref<DropdownInstance>();
const options: {
  value: ThemeMode;
  label: string;
  description: string;
  icon: string;
}[] = [
  {
    value: "system",
    label: "跟随系统",
    description: "自动适应设备外观",
    icon: "ios_5942734685976138521",
  },
  {
    value: "light",
    label: "浅色模式",
    description: "明亮清爽的蓝白界面",
    icon: "ios_5769527287812723055",
  },
  {
    value: "dark",
    label: "深色模式",
    description: "柔和舒适的深色界面",
    icon: "ios_5769143090103193926",
  },
];
const selected = computed(
  () => options.find((option) => option.value === theme.mode.value)!,
);
const popperOptions = {
  modifiers: [
    { name: "offset", options: { offset: [0, 10] } },
    { name: "preventOverflow", options: { padding: 8 } },
  ],
};

async function change(value: ThemeMode) {
  theme.setMode(value);
  await nextTick();
  trigger.value?.focus({ preventScroll: true });
}

function onMenuKeydown(event: KeyboardEvent) {
  if (event.key !== "Tab") return;
  dropdown.value?.handleClose();
  trigger.value?.focus({ preventScroll: true });
}
</script>
<template>
  <el-dropdown
    ref="dropdown"
    class="theme-dropdown"
    trigger="click"
    placement="bottom-end"
    popper-class="theme-menu-popper"
    :show-arrow="false"
    :popper-options="popperOptions"
    @command="change"
    @visible-change="open = $event"
  >
    <button
      ref="trigger"
      type="button"
      class="theme-switcher"
      :class="{ 'is-open': open }"
      :aria-label="`显示主题，当前：${selected.label}`"
    >
      <IosIcon :name="selected.icon" />
      <span>{{ selected.label }}</span>
      <IosIcon name="right" class="theme-switcher-chevron" />
    </button>
    <template #dropdown>
      <div class="theme-menu-heading" aria-hidden="true">显示主题</div>
      <el-dropdown-menu @keydown.capture="onMenuKeydown">
        <el-dropdown-item
          v-for="option in options"
          :key="option.value"
          :command="option.value"
          :class="{ 'is-selected': theme.mode.value === option.value }"
          :aria-current="theme.mode.value === option.value ? 'true' : undefined"
        >
          <span class="theme-option-icon"><IosIcon :name="option.icon" /></span>
          <span class="theme-option-copy">
            <span class="theme-option-label">{{ option.label }}</span>
            <span class="theme-option-description">{{ option.description }}</span>
          </span>
          <IosIcon
            v-if="theme.mode.value === option.value"
            name="check"
            class="theme-option-check"
          />
          <span
            v-if="theme.mode.value === option.value"
            class="visually-hidden"
            >已选择</span
          >
        </el-dropdown-item>
      </el-dropdown-menu>
    </template>
  </el-dropdown>
</template>
