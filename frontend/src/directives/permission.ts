/**
 * vue3-element-admin v-has-perm adapter for the Go access response.
 * Upstream: youlaitech/vue3-element-admin, MIT, 3afbb6343f1a765219061c6eab93ecd29a05fa85.
 * React to refreshed permissions instead of permanently removing a DOM node.
 * API authorization and field filtering are always enforced by the server.
 */
import { shallowRef, watchEffect, type Directive } from "vue";
import { useAuth, type PermissionRequirement } from "../lib/auth";

type State = {
  required: ReturnType<typeof shallowRef<PermissionRequirement>>;
  all: ReturnType<typeof shallowRef<boolean>>;
  stop: () => void;
};
const states = new WeakMap<HTMLElement, State>();

export const hasPerm: Directive<HTMLElement, PermissionRequirement> = {
  beforeMount(el, binding) {
    const auth = useAuth();
    const required = shallowRef(binding.value);
    const all = shallowRef(!!binding.modifiers.all);
    const originalDisplay = el.style.display;
    const originalPriority = el.style.getPropertyPriority("display");
    const stop = watchEffect(
      () => {
        if (auth.hasPerm(required.value, all.value)) {
          if (originalDisplay) {
            el.style.setProperty("display", originalDisplay, originalPriority);
          } else {
            el.style.removeProperty("display");
          }
        } else {
          el.style.setProperty("display", "none", "important");
        }
      },
      { flush: "sync" },
    );
    states.set(el, { required, all, stop });
  },
  updated(el, binding) {
    const state = states.get(el);
    if (state) {
      state.required.value = binding.value;
      state.all.value = !!binding.modifiers.all;
    }
  },
  unmounted(el) {
    states.get(el)?.stop();
    states.delete(el);
  },
};
