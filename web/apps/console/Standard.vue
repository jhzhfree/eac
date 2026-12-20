<script setup lang="ts">
import { ref, onMounted, onUnmounted, computed } from "vue";
import { t } from "./i18n";
const props = defineProps<{
  leaseMonitor: boolean;
  documents: Record<string, string>;
  policies: Record<string, unknown>;
  actor: { Role: string; ID: string };
  page: string;
  api: (path: string, body?: unknown) => Promise<unknown>;
  reason: string;
  version: number;
}>();
const emit = defineEmits<{ refresh: []; releases: [] }>();
type Job = {
  id: string;
  owner: string;
  applicant: string;
  delegate: string;
  instance: string;
  tool: string;
  revision: string;
  account: string;
  project: string;
  expires: string;
  started: string;
  digest: string;
  risk: string;
  title?: string;
  arguments?: Record<string, unknown>;
  receipt: number;
  receiptAttempts?: number;
  receiptNext?: string | null;
  receiptLease?: string | null;
  reconciliationRequestedAt?: string;
  status: string;
};
type Entry = {
  target: string;
  action: string;
  at: string;
  actor: string;
  detail: unknown;
};
const jobs = ref<Job[]>([]),
  events = ref<Entry[]>([]),
  alerts = ref<Record<string, number>>({});
const busy = ref(false),
  pending = ref(false),
  employeeReconciliation = ref(false),
  message = ref(""),
  output = ref<unknown>(),
  pageIndex = ref(0);
const filter = ref({
  actor: "",
  trace: "",
  resource: "",
  status: "",
  from: "",
  until: "",
});
const target = ref({
  System: "",
  Service: "",
  OperationID: "",
  Instance: "",
  policy: "",
  environment: "test",
});
const operationIds = ref<string[]>([]);
let selection = 0;
const references = ref<File[]>([]);
function selectReferences(event: Event) {
  references.value = Array.from((event.target as HTMLInputElement).files ?? []);
}
const remote = ref("");
async function selectRemote() {
  const seq = ++selection;
  file.value = undefined;
  references.value = [];
  operationIds.value = [];
  target.value.OperationID = "";
  message.value = "";
  target.value.System = props.documents[remote.value] ?? "";
  if (!remote.value) return;
  try {
    const res = (await props.api("/admin/v1/imports/operations", {
      Remote: remote.value,
      System: target.value.System,
    })) as { operations: string[] };
    if (seq !== selection) return;
    if (!res.operations.length) throw Error();
    operationIds.value = res.operations;
    if (res.operations.length === 1)
      target.value.OperationID = res.operations[0] ?? "";
  } catch {
    if (seq === selection) message.value = t("无法读取白名单来源");
  }
}
async function selectFile(event: Event) {
  const seq = ++selection;
  const selected = (event.target as HTMLInputElement).files?.[0];
  file.value = undefined;
  operationIds.value = [];
  target.value.OperationID = "";
  message.value = "";
  if (!selected) return;
  try {
    if (selected.size > 30000) throw Error();
    const res = (await props.api("/admin/v1/imports/operations", {
      Document: await selected.text(),
    })) as { operations: string[] };
    if (seq !== selection) return;
    if (!Array.isArray(res.operations) || !res.operations.length) throw Error();
    operationIds.value = res.operations;
    target.value.OperationID =
      res.operations.length === 1 ? (res.operations[0] ?? "") : "";
    file.value = selected;
  } catch {
    if (seq === selection) message.value = t("输入无效");
  }
}
const file = ref<File>(),
  query = ref("");
const alertLabels: Record<string, string> = {
  deliveryFailed: "通知投递失败",
  deliveryDelayed: "通知投递积压",
  leaseStale: "租约巡检超时",
  leaseFailures: "租约连续失败",
  leaseOverdue: "租约撤销积压",
  leaseRetries: "租约重复失败",
  pending: "待审核",
  identityFailures: "身份异常",
  identityOutages: "身份服务中断",
  connectorFailures: "连接异常",
  backlog: "积压",
  unknown: "待对账",
  auditDelay: "审计延迟",
  revocationDelay: "撤销延迟",
};
const visible = computed(() =>
  jobs.value.filter(
    (j) =>
      (!pending.value || j.status === "PENDING_APPROVAL") &&
      (!employeeReconciliation.value ||
        (j.status === "UNKNOWN" && j.reconciliationRequestedAt)) &&
      [j.id, j.instance, j.tool, String(j.receipt)]
        .join(" ")
        .includes(query.value),
  ),
);
let active = true;
onUnmounted(() => {
  active = false;
  jobs.value = [];
  events.value = [];
});
async function perform(task: () => Promise<void>) {
  if (!active || busy.value) return;
  message.value = "";
  output.value = null;
  if (!navigator.onLine) {
    message.value = t("仅允许在线操作");
    return;
  }
  busy.value = true;
  try {
    await task();
  } catch (e) {
    message.value = e instanceof Error ? e.message : t("加载失败");
  } finally {
    busy.value = false;
  }
}
async function audit(download = false) {
  const params = new URLSearchParams({
    page: String(pageIndex.value),
    limit: "30",
  });
  for (const [k, v] of Object.entries(filter.value))
    if (v)
      params.set(
        k,
        k === "from" || k === "until" ? new Date(v).toISOString() : v,
      );
  if (download) params.set("export", "1");
  const rows = await props.api("/admin/v1/events?" + params);
  if (!active || !Array.isArray(rows)) return;
  events.value = rows;
  if (download) {
    const link = document.createElement("a");
    link.href = URL.createObjectURL(
      new Blob([JSON.stringify(rows)], { type: "application/json" }),
    );
    link.download = "audit.json";
    link.click();
    setTimeout(() => URL.revokeObjectURL(link.href), 1000);
  }
}
const leaseRows = ref<
  Array<{
    zone: string;
    scope: string;
    inventoryEnabled: boolean;
    checked: string;
    lastSuccess: string;
    stale: boolean;
    compensated: number;
    consecutiveFailures: number;
    outstanding: number;
    overdue: number;
    oldestSeconds: number;
  }>
>([]);
async function load() {
  if (props.page === "审计记录") return audit();
  if (props.page === "标准工具") return;
  const res = await props.api("/admin/v1/alerts");
  if (active && res && typeof res === "object")
    alerts.value = res as Record<string, number>;
  if (props.page === "工作台" && props.leaseMonitor) {
    const health = await props.api("/admin/v1/lease-health");
    if (active && Array.isArray(health)) leaseRows.value = health;
  }
  if (props.page === "审批与任务") {
    const rows = await props.api(employeeReconciliation.value
      ? "/admin/v1/jobs?oa_reconciliation=requested"
      : "/admin/v1/jobs");
    if (active && Array.isArray(rows)) jobs.value = rows;
  }
}
let refreshTimer: number | undefined;
onMounted(() => {
  perform(load);
  if (props.page === "工作台")
    refreshTimer = window.setInterval(() => {
      if (!document.hidden && !busy.value) perform(load);
    }, 30000);
});
onUnmounted(() => window.clearInterval(refreshTimer));
function decide(j: Job, action: string) {
  perform(async () => {
    if (
      ["approve", "reject"].includes(action) &&
      Date.now() >= Date.parse(j.expires)
    )
      throw Error(t("任务已过期，请刷新"));
    if (
      !confirm(
        [
          t("确认执行"),
          action,
          j.tool,
          j.instance,
          j.title ?? JSON.stringify(j.arguments),
          j.digest,
        ].join("\n"),
      )
    )
      return;
    if (!navigator.onLine) throw Error(t("仅允许在线操作"));
    await props.api("/admin/v1/decisions", {
      ID: j.id,
      Digest: j.digest,
      Action: action,
      Reason: props.reason,
    });
    message.value = t("已保存");
    await load();
  });
}
function tools(mode: string) {
  perform(async () => {
    const x = target.value;
    if (mode === "import") {
      if (remote.value) {
        if (!operationIds.value.includes(x.OperationID))
          throw Error(t("输入无效"));
        output.value = await props.api("/admin/v1/imports", {
          System: x.System,
          Service: x.Service,
          OperationID: x.OperationID,
          Version: props.version,
          Remote: remote.value,
        });
        emit("refresh");
        return;
      }
      if (!file.value || file.value.size > 30000) throw Error(t("输入无效"));
      const docs = references.value;
      if (
        docs.length > 8 ||
        docs.reduce((sum, d) => sum + d.size, 0) > 90000 ||
        docs.some((d) => d.size > 30000) ||
        new Set(docs.map((d) => d.name)).size !== docs.length
      )
        throw Error(t("输入无效"));
      const Document = await file.value.text();
      const References = Object.fromEntries(
        await Promise.all(docs.map(async (d) => [d.name, await d.text()])),
      );

      output.value = await props.api("/admin/v1/imports", {
        System: x.System,
        Service: x.Service,
        OperationID: x.OperationID,
        Version: props.version,
        Document,
        References,
      });
      emit("refresh");
      return;
    }
    if (mode === "preview") {
      output.value = await props.api("/admin/v1/preview", {
        ID: x.Service + "/" + x.OperationID,
        Grant: { Instance: x.Instance, Action: "invoke" },
      });
      return;
    }
    if (mode.startsWith("connect")) {
      const path = "/admin/v1/connections" + mode.slice(7);
      const response = await props.api(
        path,
        mode === "connect" ? undefined : {},
      );
      output.value = response;
      if (
        response &&
        typeof response === "object" &&
        "url" in response &&
        typeof response.url === "string" &&
        response.url.startsWith("https://")
      )
        location.assign(response.url);
      return;
    }
    await props.api("/admin/v1/commands", {
      Action: mode,
      ID: x.policy,
      Policy: { Environment: x.environment, MaxRisk: "R2" },
      Reason: props.reason,
      Version: props.version,
    });
    emit("refresh");
  });
}
</script>
<template>
  <p class="error" v-if="message">{{ message }}</p>
  <article v-if="page === '工作台' || page === '审批与任务'">
    <h2>{{ t("告警与待办") }}</h2>
    <div class="counters">
      <span v-for="(v, k) in alerts" :key="k"
        >{{ t(alertLabels[k] ?? k) }} · {{ v }}</span
      >
    </div>
  </article>
  <article v-for="row in leaseRows" :key="row.scope">
    <b>{{ t("租约对账监控") }} · {{ row.zone }} / {{ row.scope }}</b>
    <p>
      {{ row.inventoryEnabled ? t("已启用清单核对") : t("未启用清单核对") }} ·
      {{ t("最近成功") }}
      {{ row.lastSuccess ? new Date(row.lastSuccess).toLocaleString() : "—" }}
    </p>
    <strong v-if="row.stale">{{ t("租约巡检超时") }}</strong>
    <p>
      {{ t("连续失败次数") }} {{ row.consecutiveFailures }} ·
      {{ t("累计补偿入队") }} {{ row.compensated }}
    </p>
    <p>
      {{ t("数据库未结租约") }} {{ row.outstanding }} · {{ t("到期待处理") }}
      {{ row.overdue }} · {{ t("最长等待秒数") }} {{ row.oldestSeconds }}
    </p>
  </article>
  <template v-if="page === '审批与任务'">
    <form @submit.prevent="perform(load)">
      <input
        v-model="query"
        :placeholder="t('业务调用进度')"
        :aria-label="t('业务调用进度')"
      />
      <label
        ><input type="checkbox" v-model="pending" />{{ t("仅看待审批") }}</label
      >
      <label>
        <input type="checkbox" v-model="employeeReconciliation" :disabled="busy"
          @change="pending = false; perform(load)" />
        {{ t("仅看员工发起的待对账任务") }}
      </label>
      <button :disabled="busy">{{ t("刷新") }}</button>
    </form>
    <p v-if="!visible.length && !busy">{{ t("没有任务") }}</p>
    <article v-for="j in visible" :key="j.id">
      <em>{{ j.risk }} · {{ j.status }}</em>
      <h2>{{ j.tool }} · {{ j.instance }}</h2>
      <p>
        {{ t("负责人") }} {{ j.owner }} · {{ t("申请人") }} {{ j.applicant }} ·
        {{ t("委托主体") }} {{ j.delegate || "—" }}
      </p>
      <p>
        {{ t("目标范围") }} {{ j.project }} / {{ j.account }} ·
        {{ t("业务回执") }} {{ j.receipt || "—" }}
      </p>
      <p v-if="j.reconciliationRequestedAt">
        {{ t("员工请求对账时间") }}
        {{ new Date(j.reconciliationRequestedAt).toLocaleString() }}
      </p>
      <p v-if="j.status === 'UNKNOWN' && j.receiptAttempts !== undefined">
        {{ t("联邦回执查询次数") }} {{ j.receiptAttempts }} ·
        <template
          v-if="j.receiptLease && Date.parse(j.receiptLease) > Date.now()"
          >{{ t("正在核对联邦回执") }}</template
        >
        <template v-else-if="j.receiptNext"
          >{{ t("下次自动核对") }}
          {{ new Date(j.receiptNext).toLocaleString() }}</template
        >
        <strong v-else>{{ t("自动核对已暂停，请人工核实") }}</strong>
      </p>
      <p>{{ t("到期时间") }} {{ new Date(j.expires).toLocaleString() }}</p>
      <pre v-if="j.arguments">{{ JSON.stringify(j.arguments, null, 2) }}</pre>
      <b v-if="j.title">{{ t("计划变更") }} · {{ j.title }}</b>
      <details>
        <summary>{{ t("版本与摘要") }}</summary>
        <code>{{ j.revision }}</code><code>{{ j.digest }}</code>
      </details>
      <code>{{ t("调用编号") }} · {{ j.id }}</code>
      <template
        v-if="j.status === 'PENDING_APPROVAL' && actor.Role === 'reviewer'"
      >
        <p>{{ t("提交决定后仍会重新核验权限") }}</p>
        <button
          :disabled="
            busy ||
            [j.applicant, j.owner, j.delegate, j.instance].includes(actor.ID)
          "
          @click="decide(j, 'approve')"
        >
          {{ t("批准") }}
        </button>
        <button :disabled="busy" @click="decide(j, 'reject')">
          {{ t("拒绝") }}
        </button></template
      >
      <button
        v-if="
          actor.Role === 'operator' &&
          ['PENDING_APPROVAL', 'QUEUED', 'LEASED'].includes(j.status)
        "
        :disabled="busy"
        @click="decide(j, 'cancel')"
      >
        {{ t("取消任务") }}
      </button>
      <button
        v-if="j.status === 'UNKNOWN' && actor.Role === 'operator'"
        :disabled="busy"
        @click="decide(j, 'reconcile')"
      >
        {{ t("核对回执") }}
      </button>
    </article>
  </template>
  <template v-if="page === '审计记录'">
    <form
      @submit.prevent="
        pageIndex = 0;
        perform(() => audit());
      "
    >
      <input
        v-for="(label, k) in {
          actor: '主体',
          resource: '资源',
          trace: '调用编号',
          status: '状态',
        }"
        v-model="filter[k]"
        :placeholder="t(label)"
        :aria-label="t(label)"
      />
      <label
        >{{ t("时间范围") }}
        <input v-model="filter.from" type="datetime-local" /> —
        <input v-model="filter.until" type="datetime-local"
      /></label>
      <button :disabled="busy">{{ t("查询") }}</button>
      <button
        type="button"
        :disabled="busy || !pageIndex"
        @click="
          pageIndex--;
          perform(() => audit());
        "
      >
        {{ t("上一页") }}
      </button>
      <button
        type="button"
        :disabled="busy || events.length < 30"
        @click="
          pageIndex++;
          perform(() => audit());
        "
      >
        {{ t("下一页") }}
      </button>
      <button
        type="button"
        :disabled="busy"
        @click="perform(() => audit(true))"
      >
        {{ t("下载本页") }}
      </button>
    </form>
    <article v-for="e in events">
      <b>{{ e.action }} · {{ e.actor }}</b> <small>{{ e.at }}</small><code>{{
        e.target
      }}</code>
      <details>
        <summary>{{ t("事件详情") }}</summary>
        <pre>{{ e.detail }}</pre>
      </details>
    </article>
  </template>
  <template v-if="page === '标准工具'">
    <article>
      <h2>OpenAPI 3 · JSON / YAML</h2>
      <form @submit.prevent>
        <label v-if="actor.Role === 'author' && Object.keys(documents).length"
          >{{ t("白名单来源")
          }}<select v-model="remote" @change="selectRemote">
            <option value="">{{ t("本地上传") }}</option>
            <option
              v-for="(system, alias) in documents"
              :key="alias"
              :value="alias"
            >
              {{ alias }} · {{ system }}
            </option>
          </select></label
        >
        <input
          :readonly="!!remote"
          v-model="target.System"
          :placeholder="t('系统编号')"
        /><input v-model="target.Service" :placeholder="t('服务')" />
        <select v-if="operationIds.length" v-model="target.OperationID">
          <option value="">{{ t("选择操作") }}</option>
          <option v-for="op in operationIds">{{ op }}</option>
        </select>
        <input
          v-else
          v-model="target.OperationID"
          placeholder="operationId"
        /><input v-model="target.Instance" :placeholder="t('实例 ID')" />
        <template v-if="actor.Role === 'author'"
          ><label v-if="!remote"
            >{{ t("接口文档")
            }}<input type="file" accept=".json,.yaml,.yml" @change="selectFile"
          /></label>
          <label v-if="!remote"
            >{{ t("引用模型文件")
            }}<input
              type="file"
              multiple
              accept=".json,.yaml,.yml"
              @change="selectReferences" /></label
          ><button
            :disabled="
              (!file && !remote) || !operationIds.includes(target.OperationID)
            "
            @click="tools('import')"
          >
            {{ t("生成导入候选") }}
          </button></template
        >
        <button
          type="button"
          v-if="['author', 'reviewer'].includes(actor.Role)"
          @click="emit('releases')"
        >
          {{ t("前往能力发布试调修订") }}
        </button>
        <button
          v-if="['operator', 'reviewer'].includes(actor.Role)"
          @click="tools('preview')"
        >
          {{ t("策略预览") }}
        </button>
      </form>
    </article>
    <article>
      <h2>{{ t("策略版本") }}</h2>
      <code v-for="(v, id) in policies">{{ id }} · {{ v }}</code>
      <form @submit.prevent>
        <input
          v-if="actor.Role === 'author'"
          v-model="target.environment"
          placeholder="environment"
        />
        <input v-else v-model="target.policy" :placeholder="t('策略版本')" />
        <button v-if="actor.Role === 'author'" @click="tools('policyDraft')">
          {{ t("策略草稿") }} · R2
        </button>
        <button
          v-if="actor.Role === 'reviewer'"
          @click="tools('policyApprove')"
        >
          {{ t("批准") }}
        </button>
        <button
          v-if="actor.Role === 'operator'"
          @click="tools('policyActivate')"
        >
          {{ t("启用策略") }}
        </button>
      </form>
    </article>
    <article v-if="actor.Role === 'operator'">
      <h2>OAuth</h2>
      <button @click="tools('connect')">{{ t("读取连接状态") }}</button>
      <button @click="tools('connect/authorize')">{{ t("授权连接") }}</button>
      <button @click="tools('connect/revoke')">{{ t("撤销连接") }}</button>
    </article>
    <article v-if="output">
      <pre>{{ output }}</pre>
    </article>
  </template>
</template>
