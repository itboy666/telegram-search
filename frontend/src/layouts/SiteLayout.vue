<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from "vue";
import { useRoute } from "vue-router";
import Brand from "../components/Brand.vue";
import IosIcon from "../components/IosIcon.vue";
import ThemeSwitcher from "../components/ThemeSwitcher.vue";
import { api } from "../lib/api";
import {
  applyPublicSiteSEO,
  readSiteName,
  updatePageTitle,
  type PublicSiteSEO,
} from "../lib/siteSeo";
const name = ref(readSiteName());
const mobileMenu = ref(false);
const route = useRoute();
let mounted = true;
const navigation = [
  { to: "/", label: "发现资源", icon: "search" },
  { to: "/user/collections", label: "我的收藏", icon: "star" },
  { to: "/user/security", label: "账户安全", icon: "lock" },
];
watch(
  () => route.fullPath,
  () => {
    mobileMenu.value = false;
  },
);
onMounted(async () => {
  try {
    const config = await api<PublicSiteSEO>("/api/public/config");
    if (!mounted || route.matched[0]?.path !== "/") return;
    name.value = applyPublicSiteSEO(config);
    updatePageTitle(route.path, String(route.meta.title || "发现"));
  } catch {}
});
onBeforeUnmount(() => {
  mounted = false;
});
</script>
<template>
  <div class="site-shell site-v2">
    <header class="site-header">
      <div class="site-header-inner">
        <div class="site-brand-wrap">
          <Brand :name="name" /><span class="site-edition">连接每一份价值</span>
        </div>
        <nav class="site-desktop-nav" aria-label="网站导航">
          <router-link
            v-for="item in navigation"
            :key="item.to"
            :to="item.to"
            >{{ item.label }}</router-link
          >
        </nav>
        <div class="site-header-actions">
          <ThemeSwitcher />
          <router-link to="/user" class="site-account">
            <IosIcon name="user" /><span>个人中心</span><IosIcon name="right" />
          </router-link>
          <button
            class="site-menu-toggle"
            aria-label="打开网站菜单"
            aria-controls="site-mobile-menu"
            :aria-expanded="mobileMenu"
            @click="mobileMenu = true"
          >
            <IosIcon name="menu" />
          </button>
        </div>
      </div>
    </header>
    <main id="main" tabindex="-1"><router-view /></main>
    <footer class="site-footer">
      <div class="site-footer-brand">
        <strong>{{ name }} <span>STARINDEX</span></strong>
        <p>连接内容，发现更多可能。</p>
      </div>
      <div class="site-footer-links">
        <router-link to="/">探索资源</router-link>
        <router-link to="/user/collections">提交收录</router-link>
        <router-link to="/user">个人中心</router-link>
      </div>
      <span class="site-footer-note">公开资源目录 · 用户提交需审核</span>
    </footer>
    <el-drawer
      v-model="mobileMenu"
      title="网站导航"
      size="min(88vw, 360px)"
      class="site-mobile-drawer"
      append-to-body
    >
      <nav
        id="site-mobile-menu"
        class="site-mobile-nav"
        aria-label="移动端网站导航"
      >
        <router-link
          v-for="item in navigation"
          :key="item.to"
          :to="item.to"
          @click="mobileMenu = false"
        >
          <IosIcon :name="item.icon" /><span>{{ item.label }}</span
          ><IosIcon name="right" />
        </router-link>
        <router-link to="/user" @click="mobileMenu = false"
          ><IosIcon name="user" /><span>个人中心</span><IosIcon name="right"
        /></router-link>
      </nav>
      <div class="site-mobile-note">{{ name }} · 连接每一份价值</div>
    </el-drawer>
  </div>
</template>
