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
  role: string;
  api: (path: string, body?: unknown) => Promise<unknown>;
}>();
const emit = defineEmits<{ open: [page: string] }>();
const feed = ref<{ items: Notice[]; unread: number }>({ items: [], unread: 0 });
const failed = ref(false),
  busy = ref(false);
interface Failure {
  notice: string;
  channel: string;
  generation: number;
  system: string;
  tool: string;
  revision: string;
  due: string;
}
const failures = ref<Failure[]>([]),
  offset = ref(0),
  queued = ref(false);
interface Receipt extends Failure {
  sent: string;
  confirmation: string;
  receiptHash?: string;
}
const receipts = ref<Receipt[]>([]),
  receiptPage = ref(0),
  showReceipts = ref(false);
const labels: Record<string, string> = {
  confirmed: "业务回执",
  duplicate: "重复已确认",
  http: "HTTP 已接收",
  feishu: "飞书已接收",
  legacy: "历史投递",
};
async function loadReceipts(page: number) {
  if (busy.value) return;
  busy.value = true;
  try {
    const data = (await props.api(
      delivery + "?status=sent&offset=" + page * 50,
    )) as { items: Receipt[] };
    if (!Array.isArray(data.items)) throw Error();
    receipts.value = data.items;
    receiptPage.value = page;
    showReceipts.value = true;
    failed.value = false;
  } catch {
    failed.value = true;
  } finally {
    busy.value = false;
  }
}
const delivery = "/admin/v1/deliveries";
async function retry(row: Failure) {
  const reason = prompt(t("重投原因（请勿填写密钥）"))?.trim();
  if (!reason || busy.value) return;
  busy.value = true;
  queued.value = false;
  try {
    const { notice, channel, generation } = row;
    await props.api(delivery, { notice, channel, generation, reason });
    queued.value = true;
  } catch {
    failed.value = true;
    return;
  } finally {
    busy.value = false;
  }
  await refresh();
}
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
    if (["operator", "auditor"].includes(props.role)) {
      const data = (await props.api(delivery + "?offset=" + offset.value)) as {
        items: Failure[];
      };
      if (!Array.isArray(data?.items)) throw Error();
      failures.value = data.items;
    }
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
    <button
      v-if="role === 'operator' || role === 'auditor'"
      :disabled="busy"
      @click="loadReceipts(0)"
    >
      {{ t("投递回执") }}
    </button>
    <section v-if="showReceipts">
      <p v-if="!receipts.length">{{ t("暂无回执") }}</p>
      <article v-for="row in receipts" :key="row.notice + row.channel">
        <b
          >{{ row.system }} / {{ row.tool }} · {{ row.channel }} ·
          {{ t(labels[row.confirmation] ?? row.confirmation) }}</b
        >
        <p>{{ new Date(row.sent).toLocaleString() }}</p>
        <code>{{ row.notice }}</code>
        <p v-if="row.receiptHash">
          {{ t("回执摘要") }} · <code>{{ row.receiptHash }}</code>
        </p>
      </article>
      <button
        v-if="receiptPage"
        :disabled="busy"
        @click="loadReceipts(receiptPage - 1)"
      >
        {{ t("上一页") }}
      </button>
      <button
        v-if="receipts.length === 50"
        :disabled="busy"
        @click="loadReceipts(receiptPage + 1)"
      >
        {{ t("下一页") }}
      </button>
      <button @click="showReceipts = false">{{ t("收起回执") }}</button>
    </section>
    <section v-if="failures.length || offset || queued">
      <h3>{{ t("投递失败") }}</h3>
      <p v-if="queued" role="status">{{ t("重投已入队") }}</p>
      <article v-for="row in failures" :key="row.notice + row.channel">
        <b>{{ row.system }} / {{ row.tool }} · {{ row.channel }}</b>
        <p>
          {{ new Date(row.due).toLocaleString() }} · {{ t("重投轮次") }}
          {{ row.generation }}
        </p>
        <code>{{ row.notice }}</code> → <code>{{ row.revision }}</code>
        <button v-if="role === 'operator'" :disabled="busy" @click="retry(row)">
          {{ t("人工重投") }}
        </button>
      </article>
      <button
        v-if="offset"
        :disabled="busy"
        @click="
          offset -= 50;
          refresh();
        "
      >
        {{ t("上一页") }}
      </button>
      <button
        v-if="failures.length === 50"
        :disabled="busy"
        @click="
          offset += 50;
          refresh();
        "
      >
        {{ t("下一页") }}
      </button>
    </section>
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
