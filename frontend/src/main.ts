import { createApp } from "vue";
import { createPinia } from "pinia";
import ElementPlus from "element-plus";
import zhCn from "element-plus/es/locale/lang/zh-cn";
import "element-plus/dist/index.css";
import "element-plus/theme-chalk/dark/css-vars.css";
import "./style.css";
import "./commerce.css";
import "./experience.css";
import "./theme.css";
import "./site-redesign.css";
import App from "./App.vue";
import { router } from "./router";
import { initTheme } from "./lib/theme";
import { hasPerm } from "./directives/permission";
const stopTheme = initTheme();
if (import.meta.hot) import.meta.hot.dispose(stopTheme);
createApp(App)
  .directive("has-perm", hasPerm)
  .use(createPinia())
  .use(router)
  .use(ElementPlus, { locale: zhCn })
  .mount("#app");
