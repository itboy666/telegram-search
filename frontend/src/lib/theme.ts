import { computed, readonly, ref } from "vue";

export type ThemeMode = "system" | "light" | "dark";
const key = "starindex-theme";
const mode = ref<ThemeMode>("system");
const systemDark = ref(false);
const dark = computed(
  () => mode.value === "dark" || (mode.value === "system" && systemDark.value),
);
let stop: (() => void) | undefined;

function storedMode(): ThemeMode {
  try {
    const value = localStorage.getItem(key);
    if (value === "light" || value === "dark") return value;
  } catch {
    // Theme switching remains usable when browser storage is unavailable.
  }
  return "system";
}

function applyTheme() {
  document.documentElement.classList.toggle("dark", dark.value);
  document.documentElement.dataset.theme = dark.value ? "dark" : "light";
  document.documentElement.style.colorScheme = dark.value ? "dark" : "light";
  document
    .querySelector('meta[name="theme-color"]')
    ?.setAttribute("content", dark.value ? "#0b1220" : "#f5f8fd");
}

export function initTheme() {
  stop?.();
  const media = window.matchMedia("(prefers-color-scheme: dark)");
  mode.value = storedMode();
  systemDark.value = media.matches;
  const updateSystem = () => {
    systemDark.value = media.matches;
    applyTheme();
  };
  const updateStorage = (event: StorageEvent) => {
    if (event.key !== key && event.key !== null) return;
    mode.value = storedMode();
    applyTheme();
  };
  media.addEventListener("change", updateSystem);
  window.addEventListener("storage", updateStorage);
  applyTheme();
  stop = () => {
    media.removeEventListener("change", updateSystem);
    window.removeEventListener("storage", updateStorage);
    stop = undefined;
  };
  return stop;
}

export function useTheme() {
  return {
    mode: readonly(mode),
    dark: readonly(dark),
    setMode(value: ThemeMode) {
      if (!["system", "light", "dark"].includes(value)) return;
      mode.value = value;
      try {
        localStorage.setItem(key, value);
      } catch {
        /* Storage is optional. */
      }
      applyTheme();
    },
  };
}
