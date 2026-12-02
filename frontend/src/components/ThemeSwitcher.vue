<script setup lang="ts">
import IosIcon from "./IosIcon.vue";
import { useTheme, type ThemeMode } from "../lib/theme";
const theme = useTheme();
function change(event: Event) {
  theme.setMode((event.target as HTMLSelectElement).value as ThemeMode);
}
</script>
<template>
  <label class="theme-switcher">
    <IosIcon name="settings" />
    <span class="visually-hidden">显示主题</span>
    <select :value="theme.mode.value" aria-label="显示主题" @change="change">
      <option value="system">跟随系统</option>
      <option value="light">浅色模式</option>
      <option value="dark">深色模式</option>
    </select>
  </label>
</template>
