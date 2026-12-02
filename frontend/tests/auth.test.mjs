import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import test from "node:test";

const require = createRequire(new URL("../package.json", import.meta.url));
const { createPinia, setActivePinia } = require("pinia");
const ts = require("typescript");

function loadTypeScript(path, imports = {}) {
  const source = readFileSync(new URL(path, import.meta.url), "utf8");
  const code = ts.transpileModule(source, {
    compilerOptions: {
      target: ts.ScriptTarget.ES2022,
      module: ts.ModuleKind.CommonJS,
    },
  }).outputText;
  const module = { exports: {} };
  new Function("require", "module", "exports", code)(
    (id) => imports[id] || require(id),
    module,
    module.exports,
  );
  return module.exports;
}

// Compile the real store without a browser or a mock backend. Only transport
// is substituted so request order and revocation can be controlled precisely.
function fixture() {
  const requests = [];
  const csrf = {};
  const transport = {
    csrf,
    api: (url) =>
      new Promise((resolve, reject) => requests.push({ url, resolve, reject })),
  };
  const { useAuth } = loadTypeScript("../src/lib/auth.ts", {
    "./api": transport,
  });
  setActivePinia(createPinia());
  return { auth: useAuth(), requests, csrf };
}

function identity(id = 1, permissions = ["resources.read"]) {
  return {
    user: { id },
    csrf_token: `csrf-${id}`,
    access: {
      super: false,
      permissions,
      fields: { resources: { read: ["title"], write: [] } },
      roles: [{ id: 1, name: "只读" }],
    },
  };
}

test("permission adapter denies empty requests and preserves any/all semantics", async () => {
  const { auth, requests } = fixture();
  const ready = auth.ensure("admin");
  requests[0].resolve(identity());
  await ready;
  assert.equal(auth.hasPerm("resources.read"), true);
  assert.equal(auth.hasPerm(["resources.update", "resources.read"]), true);
  assert.equal(
    auth.hasPerm(["resources.update", "resources.read"], true),
    false,
  );
  assert.equal(auth.hasPerm([], true), false);
  assert.equal(auth.hasPerm("access.manage"), false);
  assert.deepEqual(
    auth.writable("resources", { title: "x", status: "published" }),
    {},
  );
});

test("parallel checks share a request but later navigation refreshes permissions", async () => {
  const { auth, requests } = fixture();
  const first = auth.ensure("admin");
  const parallel = auth.ensure("admin");
  assert.equal(requests.length, 1);
  requests[0].resolve(identity());
  assert.equal(await first, true);
  assert.equal(await parallel, true);
  const refresh = auth.ensure("admin");
  assert.equal(requests.length, 2);
  requests[1].resolve(identity(1, []));
  await refresh;
  assert.equal(auth.can("resources.read"), false);
});

test("a stale me response cannot restore an account after logout", async () => {
  const { auth, requests, csrf } = fixture();
  const pending = auth.ensure("admin");
  const logout = auth.logout("admin");
  requests[1].resolve({});
  await logout;
  requests[0].resolve(identity());
  assert.equal(await pending, false);
  assert.equal(auth.users.admin, null);
  assert.equal(auth.can("resources.read"), false);
  assert.equal(csrf.admin, undefined);
});

test("a stale failed check cannot clear a newly logged-in admin", async () => {
  const { auth, requests, csrf } = fixture();
  const pending = auth.ensure("admin");
  const login = auth.login("admin", { username: "fixture" });
  requests[1].resolve(identity(2, ["users.read"]));
  await login;
  requests[0].reject(new Error("old session expired"));
  assert.equal(await pending, true);
  assert.equal(auth.users.admin.id, 2);
  assert.equal(auth.can("users.read"), true);
  assert.equal(csrf.admin, "csrf-2");
});

test("clearing an admin identity preserves the separate user identity", async () => {
  const { auth, requests, csrf } = fixture();
  const admin = auth.ensure("admin");
  const user = auth.ensure("user");
  requests[0].resolve(identity(1));
  requests[1].resolve(identity(3));
  await Promise.all([admin, user]);
  auth.clear("admin");
  assert.equal(auth.users.admin, null);
  assert.equal(auth.users.user.id, 3);
  assert.equal(csrf.user, "csrf-3");
  assert.equal(csrf.admin, undefined);
});

test("permission directive responds to grants, revocation and changing requirements", () => {
  const { auth } = fixture();
  const { hasPerm } = loadTypeScript("../src/directives/permission.ts", {
    "../lib/auth": { useAuth: () => auth },
  });
  const style = {
    display: "inline-flex",
    priority: "",
    getPropertyPriority() {
      return this.priority;
    },
    setProperty(_, value, priority) {
      this.display = value;
      this.priority = priority;
    },
    removeProperty() {
      this.display = "";
      this.priority = "";
    },
  };
  const el = { style };
  hasPerm.beforeMount(el, { value: "resources.update", modifiers: {} });
  assert.equal(style.display, "none");
  auth.access.permissions = ["resources.update"];
  assert.equal(style.display, "inline-flex");
  hasPerm.updated(el, {
    value: ["resources.update", "resources.read"],
    modifiers: { all: true },
  });
  assert.equal(style.display, "none");
  auth.access.permissions = ["resources.update", "resources.read"];
  assert.equal(style.display, "inline-flex");
  auth.clear("admin");
  assert.equal(style.display, "none");
  hasPerm.unmounted(el);
  auth.access.permissions = ["resources.update", "resources.read"];
  assert.equal(style.display, "none");
});
