<script setup lang="ts">
import { ref } from "vue";
import { t } from "./i18n";
const props = defineProps<{
  role: string;
  api: (path: string, body?: unknown) => Promise<unknown>;
}>();
const endpoint = "/admin/v1/silences";
const alerts = [
  "EACLeaseUnhealthy",
  "EACDeliveryBlocked",
  "EACScrapeDown",
  "EACReceiptMismatch",
];
const alert = ref(alerts[0]),
  minutes = ref(30),
  busy = ref(false),
  failed = ref(false);
const cluster = ref<{ reachable: number; total: number; synced: boolean }>();
const rows = ref<
  {
    id: string;
    copies: number;
    divergent: boolean;
    alert: string;
    reason: string;
    endsAt: string;
  }[]
>([]);
async function refresh(change?: object) {
  if (busy.value) return;
  busy.value = true;
  try {
    if (change) await props.api(endpoint, change);
    const data = (await props.api(endpoint)) as {
      items: typeof rows.value;
      reachable: number;
      total: number;
      synced: boolean;
    };
    cluster.value = data;
    if (!Array.isArray(data.items)) throw Error();
    rows.value = data.items;
    failed.value = false;
  } catch {
    failed.value = true;
  } finally {
    busy.value = false;
  }
}
function update(id?: string) {
  const reason = prompt(t("静默操作原因（请勿填写密钥）"))?.trim();
  if (!reason) return;
  refresh(
    id
      ? { id, reason }
      : { alert: alert.value, minutes: minutes.value, reason },
  );
}
</script>
<template>
  <details @toggle="($event.target as HTMLDetailsElement).open && refresh()">
    <summary>{{ t("告警静默") }}</summary>
    <p v-if="failed" role="alert">{{ t("请刷新并核对静默状态") }}</p>
    <p v-if="cluster && cluster.total > 1 && !failed">
      {{ t("告警节点可达") }} {{ cluster.reachable }}/{{ cluster.total }} ·
      {{ t(cluster.synced ? "静默已同步" : "静默同步待确认") }}
    </p>
    <button :disabled="busy" @click="refresh()">{{ t("刷新") }}</button>
    <form v-if="role === 'operator'" @submit.prevent="update()">
      <label
        >{{ t("告警名称")
        }}<select v-model="alert">
          <option v-for="name in alerts" :key="name">{{ name }}</option>
        </select></label
      >
      <label
        >{{ t("静默时长（分钟）")
        }}<input
          type="number"
          min="1"
          max="120"
          required
          v-model.number="minutes"
      /></label>
      <button :disabled="busy">{{ t("创建静默") }}</button>
    </form>
    <article v-for="row in rows" :key="row.id">
      <b>{{ row.alert }}</b> · {{ new Date(row.endsAt).toLocaleString() }}
      <p>{{ row.reason }}</p>
      <p v-if="cluster && cluster.total > 1">
        {{ t("静默副本") }} {{ row.copies }}/{{ cluster.total }}
        <strong v-if="row.divergent">{{ t("内容冲突，暂停解除") }}</strong>
      </p>
      <button
        v-if="role === 'operator'"
        :disabled="busy || row.divergent"
        @click="update(row.id)"
      >
        {{ t("解除静默") }}
      </button>
    </article>
  </details>
</template>
