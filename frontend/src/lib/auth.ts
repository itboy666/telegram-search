import { defineStore } from "pinia";
import { reactive, ref } from "vue";
import { api, csrf } from "./api";

export type AdminAccess = {
  super: boolean;
  permissions: string[];
  fields: Record<string, { read: string[]; write: string[] }>;
  roles: { id: number; name: string }[];
};
export type PermissionRequirement = string | string[];
const emptyAccess = (): AdminAccess => ({
  super: false,
  permissions: [],
  fields: {},
  roles: [],
});

export const useAuth = defineStore("auth", () => {
  const users = reactive<Record<string, any>>({ admin: null, user: null });
  const access = ref<AdminAccess>(emptyAccess());
  const revisions: Record<string, number> = {};
  const pending = new Map<string, Promise<boolean>>();

  function setAccess(value?: AdminAccess) {
    access.value = value || emptyAccess();
  }
  function can(permission: string) {
    return access.value.permissions.includes(permission);
  }
  // Matches vue3-element-admin's v-has-perm API. An array means any
  // permission; `.all` is available on the directive for an intersection.
  function hasPerm(required: PermissionRequirement, all = false) {
    const permissions = typeof required === "string" ? [required] : required;
    if (!Array.isArray(permissions) || !permissions.length) return false;
    return all ? permissions.every(can) : permissions.some(can);
  }
  function readField(module: string, field: string) {
    return access.value.fields[module]?.read.includes(field) ?? false;
  }
  function writeField(module: string, field: string) {
    return access.value.fields[module]?.write.includes(field) ?? false;
  }
  function writable(module: string, values: Record<string, any>) {
    return Object.fromEntries(
      Object.entries(values).filter(([key]) => writeField(module, key)),
    );
  }
  function invalidate(scope: string) {
    revisions[scope] = (revisions[scope] || 0) + 1;
    pending.delete(scope);
  }
  function clear(scope: string) {
    invalidate(scope);
    users[scope] = null;
    delete csrf[scope];
    if (scope === "admin") setAccess();
  }
  function ensure(scope: string): Promise<boolean> {
    const existing = pending.get(scope);
    if (existing) return existing;
    const revision = revisions[scope] || 0;
    const request = (async () => {
      try {
        const r = await api(`/${scope}/api/me`);
        if ((revisions[scope] || 0) !== revision) return !!users[scope];
        users[scope] = r.user;
        csrf[scope] = r.csrf_token;
        if (scope === "admin") setAccess(r.access);
        return true;
      } catch {
        if ((revisions[scope] || 0) === revision) clear(scope);
        return !!users[scope];
      }
    })();
    pending.set(scope, request);
    void request.finally(() => {
      if (pending.get(scope) === request) pending.delete(scope);
    });
    return request;
  }
  async function login(scope: string, values: unknown, register = false) {
    invalidate(scope);
    const revision = revisions[scope];
    const r = await api(
      `/${scope}/api/${register ? "register" : "login"}`,
      values,
    );
    if (revisions[scope] !== revision) return;
    users[scope] = r.user;
    csrf[scope] = r.csrf_token;
    if (scope === "admin") setAccess(r.access);
  }
  async function logout(scope: string) {
    invalidate(scope);
    const revision = revisions[scope];
    await api(`/${scope}/api/logout`, {});
    if (revisions[scope] === revision) clear(scope);
  }
  return {
    users,
    access,
    can,
    hasPerm,
    readField,
    writeField,
    writable,
    ensure,
    clear,
    login,
    logout,
  };
});
