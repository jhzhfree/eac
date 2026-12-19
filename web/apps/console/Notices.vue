<script setup lang="ts">
import { ref, onMounted, onUnmounted } from "vue";
import { t } from "./i18n";

interface Notice {
  id: string;
  kind: string;
  system: string;
  tool: string;
  at: string;
  previous: string;
  revision: string;
  risk: string;
  unread: boolean;
}
const props = defineProps<{
  api: (path: string, body?: unknown) => Promise<unknown>;
}>();
const emit = defineEmits<{ open: [page: string] }>();
const feed = ref<{ items: Notice[]; unread: number }>({ items: [], unread: 0 });
const failed = ref(false),
  busy = ref(false);
const endpoint = "/admin/v1/notifications";
const kinds: Record<string, string> = {
  quarantine: "已隔离",
  activate: "主版本切换",
  canary: "灰度切换",
  breaking: "可能不兼容",
  additive: "兼容性扩展",
  review: "需要复核",
  unknown: "无法判定",
  unchanged: "无字段变化",
};
let timer: number | undefined;
async function refresh(id?: string) {
  if (busy.value) return;
  busy.value = true;
  try {
    if (id) await props.api(endpoint, { id });
    const result = (await props.api(endpoint)) as typeof feed.value;
    if (!Array.isArray(result?.items)) throw Error();
    feed.value = result;
    failed.value = false;
  } catch {
    failed.value = true;
  } finally {
    busy.value = false;
  }
}
onMounted(() => {
  void refresh();
  timer = window.setInterval(() => {
    if (!document.hidden) void refresh();
  }, 30000);
});
onUnmounted(() => window.clearInterval(timer));
</script>
<template>
  <details>
    <summary aria-live="polite">
      {{ t("契约变更通知") }} · {{ t("未读") }} {{ feed.unread }}
      <span v-if="failed">{{ t("通知加载失败") }}</span>
    </summary>
    <button :disabled="busy" @click="refresh()">{{ t("更新通知") }}</button>
    <article v-for="n in feed.items" :key="n.id">
      <b
        >{{ n.system }} / {{ n.tool }} · {{ t(kinds[n.kind] ?? n.kind) }} ·
        {{ t(kinds[n.risk] ?? n.risk) }}</b
      >
      <p>{{ new Date(n.at).toLocaleString() }}</p>
      <code>{{ n.previous }}</code>
      <template v-if="n.revision">
        → <code>{{ n.revision }}</code></template
      >
      <p>
        <button @click="emit('open', '能力发布')">{{ t("查看契约") }}</button>
        <button v-if="n.revision" @click="emit('open', '服务订阅')">
          {{ t("查看订阅") }}
        </button>
        <button v-if="n.unread" :disabled="busy" @click="refresh(n.id)">
          {{ t("标为已读") }}
        </button>
      </p>
    </article>
  </details>
</template>
