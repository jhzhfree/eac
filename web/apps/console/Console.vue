<script setup lang="ts">
import { suiteFor } from './suite'
const suite = suiteFor('eac')

import { t, toggleLanguage, english } from "./i18n";
import ContractImpact, { type Analysis } from "./ContractImpact.vue";
import ReviewPolicy, { type ReviewPolicyView } from "./ReviewPolicy.vue";
import Silences from "./Silences.vue";
import Notices from "./Notices.vue";
import Standard from "./Standard.vue";
import { computed, ref, onMounted, watch } from "vue";
type Index<T> = Record<string, T>;
interface Shape {
  oneOf?: Shape[];
  anyOf?: Shape[];
  type: string;
  items?: Shape;
  properties?: Index<Shape>;
  required?: string[];
}
function sampleValue(node: Shape): unknown {
  const branch = node.oneOf?.[0] ?? node.anyOf?.[0];
  if (branch) return sampleValue(branch);
  if (node.type === "array" && node.items) return [sampleValue(node.items)];
  if (node.type === "object")
    return Object.fromEntries(
      Object.entries(node.properties ?? {})
        .filter(([name]) => node.required?.includes(name))
        .map(([name, field]) => [name, sampleValue(field)]),
    );
  return node.type === "boolean"
    ? true
    : node.type === "integer"
      ? 1
      : "sample";
}
interface Contract {
  method: string;
  path: string;
  inputs: Index<{
    type: string;
    constant?: string;
    schema?: Shape;
    required?: boolean;
    default?: string;
  }>;
  outputs: Index<unknown>;
}
interface Release {
  mcp?: Shape;
  remote?: string;
  contract?: Contract;
  Tag?: string;
  source?: string;
  pin?: string;
  Tool: string;
  Service: string;
  Operation: string;
  ID: string;
  Description: string;
  System: string;
  Status: string;
  Author: string;
}
interface Grant {
  reviewOf?: string;
  reviewVote?: { selection: string; until: number };
  Instance: string;
  Account: string;
  Delegate: string;
  Action: string;
  Release: string;
  Author: string;
  Status: string;
  Deny: boolean;
  Expires: number;
}
interface AccountBinding {
  autoRotate?: boolean;
  system: string;
  name: string;
  auth: string;
  project: string;
  write: boolean;
  version: string;
}
const accountDraft = ref<AccountBinding>({
  system: "",
  name: "",
  auth: "bearer",
  project: "",
  write: false,
  version: "",
});
function rotateAccount(name: string) {
  const m = data.value?.accounts[name];
  if (!m?.system || !m.auth) return;
  accountDraft.value = {
    system: m.system,
    name,
    auth: m.auth,
    project: m.project,
    write: m.write,
    autoRotate:
      data.value?.state.online?.["account/" + m.system + "/" + name]
        ?.autoRotate ?? false,
    version: "",
  };
  document.getElementById("account-version")?.focus();
}
function stageAccount() {
  const b = accountDraft.value;
  command("accountStage", "account/" + b.system + "/" + b.name, {
    Binding: {
      ...b,
      autoRotate: b.version.startsWith("bao:") && !!b.autoRotate,
    },
  });
}
interface Snapshot {
  reviewPolicy?: ReviewPolicyView;
  silenceManager?: boolean;
  leaseMonitor?: boolean;
  documents?: Index<string>;
  reviews: Index<{ analysis?: import("./ContractImpact.vue").Analysis }>;
  portal: Index<{ status: string; discover: boolean; invoke: boolean }>;
  actor: { Role: string; ID: string };
  metrics: Index<number>;
  accounts: Index<{
    project: string;
    account?: string;
    source?: string;
    write: boolean;
    disabled?: boolean;
    blocked?: boolean;
    auth?: string;
    system?: string;
  }>;
  rest: Index<{
    approval?: string[];
    routes: Index<string>;
    account: string;
    revision: string;
    auth: string;
  }>;
  connector: { Endpoint: string; Environment: string; Zone: string };
  state: {
    online?: Index<AccountBinding>;
    pendingAccounts?: Index<{
      expires: number;
      binding: AccountBinding;
      author: string;
      connector: string;
    }>;
    Version: number;
    Policies: Record<string, unknown>;
    Systems: Index<{
      Code: string;
      Name: string;
      Owner: string;
      Environment: string;
      Category: string;
    }>;
    Devices: Index<{
      Agent: string;
      Owner: string;
      App: string;
      Organization: string;
      Credential: { Expiry: number };
    }>;
    Grants: Index<Grant>;
    Releases: Index<Release>;
    Blocked: Index<boolean>;
    Active: Index<string>;
    canaries?: Index<Index<string>>;
  };
}
const data = ref<Snapshot>(),
  s = computed(() => data.value?.state),
  role = computed(() => data.value?.actor.Role);
const generation = ref(0);
const selectedReviews = ref<string[]>([]);
const reviewTargets = computed(() =>
  Object.fromEntries(
    selectedReviews.value.map((id) => [id, s.value?.Grants[id]?.Release ?? ""]),
  ),
);
const revisions = computed(() => [
  ...new Set(Object.values(reviewTargets.value)),
]);
interface Decision {
  policy: string;
  voteMinutes: number;
  risk: "low" | "medium" | "high";
  stage: "single" | "first" | "second";
  required: number;
  selection: string;
  until?: number;
}
const riskLabels = { low: "低风险", medium: "中风险", high: "高风险" };
const stageLabels = {
  single: "单人审批",
  first: "首审，需另一名审核员复核",
  second: "终审，批准后生效",
};
interface ReviewImpact {
  decision: Decision;
  version: number;
  selected: number;
  instances: number;
  accounts: number;
  localApprovalAllowed: boolean;
  pairs: {
    system: string;
    tool: string;
    target: string;
    selected: number;
    canary: number;
    writes: number;
    remote: boolean;
    risk: Decision["risk"];
    diff: Analysis;
  }[];
}
const preview = ref<ReviewImpact>();
const selection = computed(() =>
  JSON.stringify({
    Version: s.value?.Version,
    ids: selectedReviews.value,
    ...(revisions.value.length === 1
      ? { ID: revisions.value[0] }
      : { targets: reviewTargets.value }),
  }),
);
watch(selection, () => {
  preview.value = undefined;
});
function previewReviews() {
  const snapshot = selection.value;
  preview.value = undefined;
  run(async () => {
    const report = (await request(
      "/admin/v1/review-impact",
      JSON.parse(snapshot),
    )) as ReviewImpact;
    if (snapshot === selection.value && report.version === s.value?.Version)
      preview.value = report;
  });
}
function reviewBatch(action: string) {
  const ids = [...selectedReviews.value];
  const targets = reviewTargets.value;
  const groups = revisions.value;
  if (
    !ids.length ||
    groups.includes("") ||
    groups.length > 8 ||
    !reason.value.trim()
  )
    return;
  if (
    action === "batchRefuse" &&
    !confirm(t("批量拒绝") + " · " + ids.length + "\n" + groups.join("\n"))
  )
    return;
  if (groups.length === 1) command(action, groups[0], { ids });
  else command(action, "", { ids, targets });
}
const page = ref("工作台"),
  token = ref(""),
  error = ref(""),
  note = ref(""),
  secret = ref(""),
  busy = ref(false),
  filter = ref(""),
  offset = ref(0);
const reason = ref(t("试点配置")),
  system = ref({ Name: "", Owner: "", Code: "", Category: "" }),
  device = ref({
    App: "",
    Agent: "",
    Organization: "",
    Owner: "",
    Platform: "",
    Client: "",
    Subject: "",
    RequireProof: false,
  }),
  deviceId = ref("");
const zoneName = ref(""),
  cohort = ref(""),
  inspection = ref(""),
  workers = ref<
    { zone: string; online: boolean; pending: number; lastSeen: string }[]
  >([]);
function workerHealth() {
  run(async () => {
    workers.value = [];
    const res = await request("/admin/v1/workers");
    if (!res || typeof res !== "object" || Array.isArray(res))
      throw Error(t("数据格式错误"));
    const rows: Record<string, unknown> = Object.fromEntries(
      Object.entries(res),
    );
    workers.value = Object.entries(rows).map(([zone, row]) => {
      if (
        !row ||
        typeof row !== "object" ||
        !("online" in row) ||
        typeof row.online !== "boolean" ||
        !("pending" in row) ||
        typeof row.pending !== "number" ||
        !("lastSeen" in row) ||
        typeof row.lastSeen !== "string"
      )
        throw Error(t("数据格式错误"));
      return {
        zone,
        online: row.online,
        pending: row.pending,
        lastSeen: row.lastSeen,
      };
    });
    if (!workers.value.length) note.value = t("未登记区域执行器");
  });
}
function inspectSource(source: string, apply = false) {
  run(async () => {
    inspection.value = "";
    const res = await request("/admin/v1/federations", { source });
    if (
      !res ||
      typeof res !== "object" ||
      !("pin" in res) ||
      typeof res.pin !== "string"
    )
      throw Error(t("数据格式错误"));
    if (apply && manifest.value.source === source) {
      if ("system" in res && res.system !== manifest.value.System)
        throw Error(t("联邦来源与业务系统不匹配"));
      manifest.value.pin = res.pin;
      manifest.value.Operation =
        "operation" in res && res.operation === "submit" ? "submit" : "list";
    }
    inspection.value = JSON.stringify(res, null, 2);
  });
}
function rollout(r: Release) {
  const id = cohort.value;
  if (
    id &&
    confirm([t("确认分配版本"), id, r.Service, r.Tool, r.ID].join("\n"))
  )
    command("canary", r.ID, { Grant: { Instance: id } });
}
const manifest = ref({
  source: "",
  pin: "",
  Service: "",
  Tool: "",
  System: "",
  Operation: "list",
  Description: "",
  Tag: "",
});
const profile = computed(() => data.value?.rest?.[manifest.value.System]);
const mapping = ref("");
const route = ref("");
const responses = ref<Index<string>>({});
const simulations = ref<Index<unknown>>({});
const samples = ref<Index<string>>({});
function chooseRoute() {
  const [method, path] = route.value.split(" ");
  if (!method || !path) {
    mapping.value = "";
    return;
  }
  const inputs = Object.fromEntries(
    Array.from(path.matchAll(/[{]([^}]+)[}]/g), (m) => [
      m[1],
      { in: "path", target: m[1], type: "string", required: true },
    ]),
  );
  mapping.value = JSON.stringify(
    {
      method,
      path,
      inputs,
      outputs: { label: { type: "string", path: "label" } },
    },
    null,
    2,
  );
}
function resetRoute() {
  manifest.value.source = "";
  manifest.value.pin = "";
  route.value = Object.keys(profile.value?.routes ?? {})[0] ?? "";
  chooseRoute();
}
function revise(r: Release) {
  if (!r.contract) return;
  manifest.value = {
    System: r.System,
    Service: r.Service,
    Tool: r.Tool,
    Tag: r.Tag ?? "",
    Description: r.Description,
    Operation: r.Operation,
    source: "",
    pin: "",
  };
  route.value = r.contract.method + " " + r.contract.path;
  mapping.value = JSON.stringify(r.contract, null, 2);
  document.getElementById("candidate")?.scrollIntoView();
}
function submitCandidate() {
  if (!profile.value || manifest.value.source) {
    command("candidate", "", { Manifest: manifest.value });
    return;
  }
  try {
    const contract = JSON.parse(mapping.value) as Contract;
    if (!route.value || contract.method + " " + contract.path !== route.value)
      throw Error();
    command("candidate", "", {
      Manifest: {
        ...manifest.value,
        Operation: profile.value.approval?.includes(route.value)
          ? "submit"
          : contract.method === "GET"
            ? "list"
            : "create",
        contract,
      },
    });
  } catch {
    error.value = t("请核对路由与契约 JSON");
  }
}
function example(r: Release) {
  if (r.mcp) {
    const args = sampleValue(r.mcp);
    return r.Operation === "submit" && args && typeof args === "object"
      ? { ...args, key: "unique_key" }
      : args;
  }
  if (!r.contract)
    return r.Operation === "list"
      ? { page: 0 }
      : { title: t("示例工单"), key: "unique_key" };
  const args: Index<unknown> = {};
  for (const [k, f] of Object.entries(r.contract.inputs ?? {})) {
    if (f.constant || !f.required) continue;
    args[k] = sampleValue(f.schema ?? { type: f.type });
  }
  if (r.contract.method !== "GET") args.key = "unique_key";
  return args;
}
const grant = ref({
  Instance: "",
  Release: "",
  Account: "",
  Action: "both",
  Deny: false,
});
const tabs = computed(() => [
  "工作台",
  "审批与任务",
  "标准工具",
  "业务系统",
  "实例身份",
  "能力发布",
  "服务订阅",
  ...(role.value === "auditor" ? ["审计记录"] : []),
]);
const titles: Index<string> = {
  author: "发布申请人",
  reviewer: "审核员",
  operator: "运维管理员",
  user: "委托人",
  auditor: "审计员",
};
const labels: Index<string> = {
  superseded: "已被替代",
  quarantined: "已隔离",
  pending: "待审核",
  approved: "已批准",
  rejected: "已拒绝",
  revoked: "已撤销",
  refused: "未通过",
};
const systems = computed(() =>
  Object.values(s.value?.Systems ?? {}).filter((x) =>
    [x.Code, x.Name, x.Owner].join(" ").includes(filter.value),
  ),
);
const pending = computed(
  () =>
    [
      ...Object.values(s.value?.Grants ?? {}),
      ...Object.values(s.value?.Releases ?? {}),
    ].filter((x) => x.Status === "pending").length,
);
async function request(path: string, body?: unknown): Promise<unknown> {
  const r = await fetch(path, {
    method: body ? "POST" : "GET",
    headers: {
      "Content-Type": "application/json",
      ...(token.value ? { Authorization: "Bearer " + token.value } : {}),
    },
    body: body ? JSON.stringify(body) : undefined,
  });
  if (r.status === 401) {
    data.value = undefined;
    workers.value = [];
    inspection.value = "";
  }
  if (!r.ok)
    throw Error(
      (
        {
          401: t("登录凭证无效或已过期"),
          403: t("权限不足或状态不允许"),
          409: t("版本冲突，请刷新后重试"),
          400: t("检查必填字段、编号和环境配置"),
        } as Index<string>
      )[r.status] ?? t("服务暂不可用"),
    );
  return r.status === 204 ? null : r.json();
}
const availableAccounts = computed(() => {
  const rel = s.value?.Releases[grant.value.Release];
  if (rel?.mcp)
    return Object.values(data.value?.accounts ?? {})
      .filter(
        (a) => a.source === rel.source && a.system === rel.System && a.account,
      )
      .map((a) => a.account!);
  return Object.entries(data.value?.accounts ?? {})
    .filter(
      ([, a]) =>
        !a.source &&
        !a.disabled &&
        !a.blocked &&
        (rel?.contract
          ? a.system === rel.System && (rel.Operation === "list" || a.write)
          : !a.system),
    )
    .map(([id]) => id);
});
function testRelease(r: Release) {
  run(async () => {
    delete simulations.value[r.ID];
    let Input: unknown = example(r);
    if ((r.contract || r.mcp) && samples.value[r.ID]) {
      try {
        Input = JSON.parse(samples.value[r.ID] ?? "");
      } catch {
        throw Error(t("输入无效"));
      }
    }
    if (r.contract || r.mcp) {
      let Response: unknown;
      try {
        if (responses.value[r.ID]?.trim())
          Response = JSON.parse(responses.value[r.ID]!);
      } catch {
        throw Error(t("输入无效"));
      }
      const report = (await request("/admin/v1/sandbox", {
        Profile: "sandbox",
        Revision: r.ID,
        Input,
        Response,
      })) as { responseChecked: boolean; outbound: boolean; revision: string };
      if (report.outbound !== false || report.revision !== r.ID)
        throw Error(t("数据格式错误"));
      simulations.value[r.ID] = report;
      note.value = t(
        report.responseChecked
          ? "输入与模拟响应校验通过，未出站"
          : "输入校验通过，尚未校验响应",
      );
      return;
    }
    const report = await request("/admin/v1/validate", { ID: r.ID, Input });
    note.value =
      t("模拟测试通过 · 未调用业务系统") + " · " + JSON.stringify(report);
  });
}
async function load() {
  const v = await request(
    "/admin/v1/state?instance=" + encodeURIComponent(grant.value.Instance),
  );
  if (!v || typeof v !== "object" || !("state" in v) || !("actor" in v))
    throw Error(t("数据格式错误"));
  data.value = v as Snapshot;
  selectedReviews.value = [];
  generation.value++;
}
async function run(task: () => Promise<void>) {
  if (busy.value) return;
  busy.value = true;
  error.value = "";
  note.value = "";
  secret.value = "";
  try {
    await task();
  } catch (e) {
    error.value = e instanceof Error ? e.message : t("加载失败");
  } finally {
    busy.value = false;
  }
}
function command(Action: string, ID = "", fields: object = {}) {
  if (
    [
      "accountApprove",
      "accountReject",
      "block",
      "revoke",
      "rotate",
      "revokeKey",
      "activate",
      "grant",
    ].includes(Action) &&
    !confirm(t("确认执行") + " " + Action + " · " + ID + "？")
  )
    return;
  run(async () => {
    const body = {
      Action,
      ID,
      Reason: reason.value,
      Version: s.value?.Version,
      ...fields,
    };
    let riskAccepted = false;
    let reviewSelection: string | undefined;
    if (Action === "batchReapprove" || Action === "reapprove") {
      const query =
        Action === "reapprove"
          ? { ID: s.value?.Grants[ID]?.Release, ids: [ID] }
          : { ID, ...fields };
      const report = (await request("/admin/v1/review-impact", {
        ...query,
        Version: body.Version,
      })) as ReviewImpact;
      if (!report.localApprovalAllowed || report.version !== body.Version)
        throw Error(t("当前选择未通过批准校验"));
      const d = report.decision;
      reviewSelection = d.selection;
      const description = [
        t("复审策略") + " " + d.policy.slice(0, 12),
        t(riskLabels[d.risk]),
        t(stageLabels[d.stage]),
        ...report.pairs.map(
          (p) => p.tool + " → " + p.target + " × " + p.selected,
        ),
        t("确认已核对风险并继续？"),
      ].join("\n");
      if (!confirm(description)) return;
      riskAccepted = true;
    }
    const out = (await request("/admin/v1/commands", {
      ...body,
      riskAccepted,
      reviewSelection,
    })) as {
      decision?: Decision;
      invitation?: string;
      value?: string;
      version: number;
      auditId: number;
    };
    secret.value = out.invitation ?? out.value ?? "";
    note.value =
      (out.decision?.stage === "first"
        ? t("首审已记录，授权尚未生效")
        : t("已保存")) +
      " · " +
      t("审计编号") +
      " " +
      out.auditId;
    await load();
  });
}
function toggle(key: string) {
  if (!navigator.onLine) {
    error.value = t("仅允许在线操作");
    return;
  }
  if (
    !s.value?.Blocked[key] &&
    !confirm(key + " · " + t("停用后该范围内所有新请求和待执行任务将被阻断。"))
  )
    return;
  command(s.value?.Blocked[key] ? "unblock" : "block", key);
}
function subscribe() {
  command(role.value === "user" ? "delegate" : "subscribe", "", {
    Grant: { ...grant.value, Expires: Math.floor(Date.now() / 1000) + 86400 },
  });
}
function probe(Account: string) {
  run(async () => {
    await request("/admin/v1/probe", { Account });
    note.value = t("只读探测成功") + " · " + Account;
  });
}
async function logout() {
  await request("/auth/logout", {});
  location.reload();
}
function active(r: Release) {
  return (
    r.Status === "approved" &&
    s.value?.Active[r.Service + "/" + r.Tool] === r.ID
  );
}
function copy(r: Release) {
  run(async () => {
    await navigator.clipboard.writeText(
      JSON.stringify({
        url: location.origin + "/mcp/" + r.Service,
        transport: "streamable-http",
        tool: r.Tool,
        arguments: example(r),
      }),
    );
    note.value = t("已复制接入示例");
  });
}
onMounted(() => {
  if (!location.hash) load().catch(() => {});
});
</script>
<template>
  <main v-if="!data || !s" class="login suite-entry">
    <form class="suite-card" @submit.prevent="run(load)">
      <b class="brand">EAC</b>
      <button type="button" @click="toggleLanguage">
        {{ english ? "中文" : "English" }}
      </button>
      <h1>{{ t("企业连接控制台") }}</h1>
      <p>{{ t("使用企业身份管理 Agent 与业务系统的访问权限。") }}</p>
      <a href="/auth/login">{{ t("通过 Casdoor 登录 →") }}</a>
      <details>
        <summary>{{ t("本地试点登录") }}</summary>
        <input
          v-model="token"
          type="password"
          :placeholder="t('输入角色密钥')"
          autocomplete="off"
          required
        /><button :disabled="busy">{{ t("进入控制台") }}</button>
      </details>
      <p class="error">{{ error }}</p>
    </form>
  </main>
  <template v-else>
    <aside>
      <b class="brand">EAC</b><small>{{ t("企业连接与治理") }}</small>
      <nav>
        <button
          v-for="tab in tabs"
          :class="{ current: tab === page }"
          @click="
            page = tab;
            secret = '';
            note = '';
            error = '';
          "
        >
          {{ t(tab) }}
        </button>
      </nav>
      <small>V1.1 · DEV</small>
    </aside>
    <main class="workspace">
      <header>
        <button v-if="suite.enabled" class="suite-launch" type="button" aria-haspopup="dialog" :aria-label="t('切换平台')" :title="t('切换平台')" @click="suite.open(english)"></button>
        <button type="button" @click="toggleLanguage">
          {{ english ? "中文" : "English" }}
        </button>
        <h1>{{ t(page) }}</h1>
        <span
          >{{ t(titles[data.actor.Role] ?? "") }} ·
          {{ data.connector.Environment }}</span
        ><button @click="run(load)">{{ t("刷新") }}</button
        ><button @click="logout">{{ t("退出") }}</button>
      </header>
      <ReviewPolicy
        v-if="data.reviewPolicy"
        :key="
          data.actor.ID +
          data.reviewPolicy.active.id +
          (data.reviewPolicy.pending?.id || '') +
          (data.reviewPolicy.pending?.reviewer || '')
        "
        :policy="data.reviewPolicy"
        :role="data.actor.Role"
        :busy="busy"
        @command="command"
      />
      <Silences
        v-if="data.silenceManager"
        :key="data.actor.ID + data.actor.Role"
        :role="data.actor.Role"
        :api="request"
      />
      <Notices
        :key="data.actor.ID + data.actor.Role"
        :role="data.actor.Role"
        :api="request"
        @open="
          (target) => {
            page = target;
            run(load);
          }
        "
      />
      <p v-if="error" class="error">{{ error }}</p>
      <p v-if="note">{{ note }}</p>
      <article v-if="secret">
        {{ t("仅展示一次，请安全保存") }} <code>{{ secret }}</code>
        <button @click="secret = ''">{{ t("关闭") }}</button>
      </article>
      <label v-if="page !== '工作台' && page !== '审计记录'"
        >{{ t("操作原因") }} <input v-model="reason" maxlength="160"
      /></label>
      <template v-if="page === '工作台'">
        <div class="cards">
          <article
            v-for="(n, k) in {
              接入系统: Object.keys(s.Systems).length,
              'Agent 实例': Object.keys(s.Devices).length,
              已激活修订: Object.keys(s.Active).length,
              待审核: pending,
            }"
          >
            {{ t(k) }}<strong>{{ n }}</strong>
          </article>
        </div>
        <article>
          <h2>{{ t("调用结果") }}</h2>
          <div class="cards">
            <div
              v-for="(n, k) in {
                成功: data.metrics.success,
                失败或拒绝: data.metrics.failed,
                处理中: data.metrics.running,
                待对账: data.metrics.unknown,
              }"
            >
              {{ t(k) }}<strong>{{ n }}</strong>
            </div>
          </div>
        </article>
        <article>
          <section v-if="role === 'operator'">
            <button @click="workerHealth">{{ t("查询区域执行器") }}</button>
            <p v-for="w in workers" :key="w.zone">
              {{ w.zone }} · {{ w.online ? t("已连接") : t("已断连") }} ·
              {{ t("在途任务") }} {{ w.pending }} · {{ t("最近心跳") }}
              {{ new Date(w.lastSeen).toLocaleString() }}
            </p>
          </section>
          <h2>{{ t("业务连接器") }} · {{ data.connector.Zone }}</h2>
          <p v-if="data.connector.Endpoint">
            {{ t("工单连接器") }} · {{ data.connector.Endpoint }} · GET /tickets
            · POST /tickets
          </p>
          <details v-for="(p, sys) in data.rest" :key="sys">
            <summary>{{ sys }} · {{ p.account }} · {{ p.auth }}</summary>
            <code>{{ p.revision }}</code>
            <p v-for="(_, path) in p.routes">{{ path }}</p>
          </details>
          <form
            v-if="role === 'operator' && Object.keys(data.rest ?? {}).length"
            id="account-stage"
            @submit.prevent="stageAccount"
          >
            <h3>{{ t("在线登记与轮换") }}</h3>
            <select
              v-model="accountDraft.system"
              required
              :aria-label="t('关联系统')"
            >
              <option value="">{{ t("关联系统") }}</option>
              <option
                v-for="name in Object.keys(data.rest).filter(
                  (k) => s?.Systems[k],
                )"
                :key="name"
              >
                {{ name }}
              </option>
            </select>
            <input
              v-model.trim="accountDraft.name"
              required
              pattern="[A-Za-z0-9_\-]{1,64}"
              :placeholder="t('业务账号')"
            />
            <input
              v-model.trim="accountDraft.project"
              required
              pattern="[A-Za-z0-9_\-]{1,64}"
              :placeholder="t('授权项目')"
            />
            <select v-model="accountDraft.auth" :aria-label="t('认证方式')">
              <option value="bearer">Bearer</option>
              <option value="apiKey">API Key</option>
            </select>
            <label
              ><input type="checkbox" v-model="accountDraft.write" />{{
                t("允许写入")
              }}</label
            >
            <input
              required
              id="account-version"
              v-model.trim="accountDraft.version"
              pattern="[a-f0-9]{64}|bao:[1-9][0-9]{0,8}|lease:[a-zA-Z0-9_\-]{1,64}"
              maxlength="70"
              autocomplete="off"
              :placeholder="t('凭据版本')"
            />
            <small>{{
              t("填写文件摘要、bao:版本号或 lease:角色名，请勿输入密钥。")
            }}</small>
            <label v-if="accountDraft.version.startsWith('bao:')"
              ><input type="checkbox" v-model="accountDraft.autoRotate" />{{
                t("探测通过后自动切换新版本")
              }}</label
            >
            <input
              required
              v-model="reason"
              maxlength="160"
              :placeholder="t('操作原因')"
            />
            <button :disabled="busy">{{ t("提交账号审核") }}</button>
          </form>
          <section v-for="(change, id) in s.pendingAccounts" :key="id">
            <h3>{{ t("待审核") }} · {{ id }} · {{ change.author }}</h3>
            <pre>{{ JSON.stringify(change.binding, null, 2) }}</pre>
            <p>
              {{ t("审核截止") }} ·
              {{ new Date(change.expires * 1000).toLocaleString() }}
            </p>
            <code>{{ change.connector }}</code>
            <template
              v-if="role === 'reviewer' && change.author !== data.actor.ID"
            >
              <input
                v-model="reason"
                maxlength="160"
                :placeholder="t('操作原因')"
              />
              <button
                :disabled="busy || !reason.trim()"
                @click="command('accountApprove', id)"
              >
                {{ t("探测并批准") }}
              </button>
              <button
                :disabled="busy || !reason.trim()"
                @click="command('accountReject', id)"
              >
                {{ t("拒绝") }}
              </button>
            </template>
          </section>
          <p v-for="(a, id) in data.accounts">
            {{ a.system }} {{ id }} {{ a.account }} / {{ a.project }}
            {{ a.auth }} ·
            {{
              a.disabled || a.blocked
                ? t("已停用")
                : a.write
                  ? t("允许写入")
                  : t("只读")
            }}
            <button
              v-if="
                role === 'reviewer' && !a.source && !a.disabled && !a.blocked
              "
              @click="probe(id)"
            >
              {{ t("只读探测") }}
            </button>
            <button
              v-if="role === 'operator' && !a.source && a.system && !a.disabled"
              @click="toggle('account/' + a.system + '/' + id)"
            >
              {{ a.blocked ? t("恢复") : t("停用") }}
            </button>
            <button
              v-if="
                role === 'operator' &&
                !a.source &&
                a.system &&
                !a.disabled &&
                !a.blocked
              "
              @click="rotateAccount(id)"
            >
              {{ t("轮换") }}
            </button>
            <code
              v-if="a.system && s.online?.['account/' + a.system + '/' + id]"
              >{{ s.online["account/" + a.system + "/" + id]?.version }}</code
            >
          </p>
        </article>
      </template>
      <template v-if="page === '业务系统'">
        <form
          v-if="role === 'author'"
          @submit.prevent="
            command('system', '', {
              System: {
                ...system,
                Environment: data.connector.Environment,
                Zone: zoneName || data.connector.Zone,
              },
            })
          "
        >
          <input
            v-model="system.Code"
            required
            :placeholder="t('系统编号')"
          /><input
            v-model="system.Name"
            :placeholder="t('系统名称')"
            required
          /><input
            v-model="system.Owner"
            required
            :placeholder="t('负责人')"
          /><input
            v-model="system.Category"
            required
            :placeholder="t('分类')"
          /><label
            >{{ t("网络区")
            }}<input
              v-model.trim="zoneName"
              :placeholder="data.connector.Zone" /></label
          ><button>{{ t("登记系统") }}</button>
        </form>
        <input
          v-model="filter"
          @input="offset = 0"
          :placeholder="t('搜索编号、名称或负责人')"
        />
        <button :disabled="!offset" @click="offset -= 10">
          {{ t("上一页") }}
        </button>
        <button :disabled="offset + 10 >= systems.length" @click="offset += 10">
          {{ t("下一页") }}
        </button>
        <article v-for="x in systems.slice(offset, offset + 10)">
          <b>{{ x.Name }} · {{ x.Code }}</b> / {{ x.Category }} /
          {{ x.Owner }} / {{ x.Environment }}
          <button
            v-if="role === 'operator'"
            @click="toggle('system/' + x.Code)"
          >
            {{ s.Blocked["system/" + x.Code] ? t("恢复") : t("停用") }}
          </button>
        </article>
      </template>
      <template v-if="page === '实例身份'">
        <form
          v-if="role === 'operator'"
          @submit.prevent="command('invite', deviceId, { Device: device })"
        >
          <input
            v-model="deviceId"
            :placeholder="t('实例 ID')"
            required
          /><input
            v-for="(label, k) in {
              Agent: 'Agent 编号',
              App: '应用',
              Platform: '平台',
              Owner: '负责人',
              Organization: '组织',
              Client: '可选 azp',
              Subject: '可选 sub',
            }"
            v-model="device[k]"
            :placeholder="t(label)"
          /><label
            ><input type="checkbox" v-model="device.RequireProof" />{{
              t("启用持有证明")
            }}</label
          ><button>{{ t("生成邀请") }}</button>
        </form>
        <article v-for="(x, id) in s.Devices">
          <b>{{ id }} · {{ x.Agent }}</b> / {{ x.App }} / {{ x.Owner }} /
          {{ x.Organization }}
          <p>
            {{
              s.Blocked["device/" + id]
                ? t("已停用")
                : x.Credential.Expiry
                  ? t("API Key 到期") +
                    " " +
                    new Date(x.Credential.Expiry * 1000).toLocaleString()
                  : t("待注册或密钥已撤销")
            }}
          </p>
          <template v-if="role === 'operator'"
            ><button @click="toggle('device/' + id)">
              {{ s.Blocked["device/" + id] ? t("恢复") : t("停用") }}
            </button>
            <button @click="command('rotate', id)">{{ t("轮换") }}</button>
            <button @click="command('revokeKey', id)">
              {{ t("吊销 API Key") }}
            </button></template
          >
        </article>
      </template>
      <template v-if="page === '能力发布'">
        <article v-if="role === 'operator'">
          <label
            >{{ t("灰度实例")
            }}<select v-model="cohort">
              <option value="">{{ t("选择实例") }}</option>
              <option v-for="(_, id) in s.Devices" :key="id">{{ id }}</option>
            </select></label
          >
          <p>
            {{
              t(
                "指定实例独立授权，选择稳定版可回退。全量激活将清除该工具的灰度分配。",
              )
            }}
          </p>
          <p v-for="(routes, key) in s.canaries" :key="key">
            <span v-if="routes[cohort]"
              >{{ key }} · <code>{{ routes[cohort] }}</code></span
            >
          </p>
        </article>
        <article v-if="inspection">
          <pre>{{ inspection }}</pre>
          <button @click="inspection = ''">{{ t("关闭") }}</button>
        </article>
        <form
          v-if="role === 'author'"
          id="candidate"
          @submit.prevent="submitCandidate"
        >
          <select required v-model="manifest.System" @change="resetRoute">
            <option value="">{{ t("关联系统") }}</option>
            <option v-for="x in s.Systems">{{ x.Code }}</option></select
          ><input
            v-model="manifest.Service"
            :placeholder="t('服务')"
            required
          /><input
            v-model="manifest.Tool"
            :placeholder="t('工具')"
            required
          /><select
            v-if="!profile && !manifest.source"
            v-model="manifest.Operation"
          >
            <option value="list">{{ t("R0 查询") }}</option>
            <option value="create">{{ t("R1 创建") }}</option>
            <option value="submit">{{ t("R2 审批提交") }}</option></select
          ><input
            v-model="manifest.Description"
            :placeholder="t('工具描述')"
            required
          /><input v-model="manifest.Tag" :placeholder="t('标签')" />
          <section class="mapping" v-if="profile && !manifest.source">
            <label
              >{{ t("已批准路由")
              }}<select required v-model="route" @change="chooseRoute">
                <option v-for="(_, key) in profile.routes" :value="key">
                  {{ key }}
                  {{ profile.approval?.includes(String(key)) ? "· R2" : "" }}
                </option>
              </select></label
            >
            <p>{{ t("动态契约与字段映射") }} · {{ profile.account }}</p>
            <textarea
              required
              rows="16"
              spellcheck="false"
              v-model="mapping"
              :aria-label="t('动态契约与字段映射')"
            ></textarea>
            <small>{{ t("只填写业务字段，主体与项目由平台注入。") }}</small>
          </section>
          <label
            >{{ t("上游别名（可选）")
            }}<input
              v-model.trim="manifest.source"
              @input="
                manifest.pin = '';
                inspection = '';
              "
          /></label>
          <button
            type="button"
            v-if="manifest.source"
            @click="inspectSource(manifest.source, true)"
          >
            {{ t("核对上游契约") }}
          </button>
          <template v-if="manifest.pin"
            ><b>{{
              t(manifest.Operation === "submit" ? "R2 审批提交" : "R0 查询")
            }}</b
            ><code>{{ manifest.pin }}</code></template
          >
          <button :disabled="!!manifest.source && !manifest.pin">
            {{ t("提交审核") }}
          </button>
        </form>
        <article v-for="r in s.Releases">
          <b
            >{{ r.Service }} / {{ r.Tool }} ·
            <span v-if="r.remote"
              >{{ t("白名单来源") }} · {{ r.remote }} · </span
            >{{ r.contract?.method ?? r.Operation }} {{ r.contract?.path }}</b
          >
          <em>{{
            active(r) ? t("已激活") : t(labels[r.Status] ?? r.Status)
          }}</em>
          <p>{{ r.System }} · {{ r.Description }} · {{ r.Author }}</p>
          <code>{{ r.ID }}</code>
          <button
            v-if="
              r.source &&
              ['author', 'operator', 'reviewer'].includes(role ?? '')
            "
            @click="inspectSource(r.source)"
          >
            {{ t("核对上游契约") }} · {{ r.source }}
          </button>
          <ContractImpact :report="data.reviews?.[r.ID]?.analysis" />
          <details>
            <summary>{{ t("审核契约、目标和版本差异") }}</summary>
            <pre>{{ JSON.stringify(data.reviews[r.ID], null, 2) }}</pre>
            <button
              v-if="r.contract && !r.remote && role === 'author'"
              @click="revise(r)"
            >
              {{ t("复制为新修订") }}
            </button>
            <textarea
              v-if="
                (r.contract || r.mcp) &&
                (role === 'author' || role === 'reviewer')
              "
              @input="delete simulations[r.ID]"
              v-model="samples[r.ID]"
              :placeholder="JSON.stringify(example(r))"
              :aria-label="t('模拟参数')"
              rows="3"
            ></textarea>
            <template v-if="role === 'author' || role === 'reviewer'">
              <template v-if="r.contract || r.mcp">
                <p>{{ t("仅使用模拟数据，请勿填写凭据") }}</p>
                <code>test-instance · sandbox · sandbox-request</code>
                <label
                  >{{ t("模拟响应 JSON（选填）") }}
                  <textarea
                    rows="4"
                    v-model="responses[r.ID]"
                    @input="delete simulations[r.ID]"
                  ></textarea>
                </label>
              </template>
              <button :disabled="busy" @click="testRelease(r)">
                {{ t(r.contract || r.mcp ? "沙箱试调" : "模拟测试") }}
              </button>
              <pre v-if="simulations[r.ID]">{{
                JSON.stringify(simulations[r.ID], null, 2)
              }}</pre>
            </template>
          </details>
          <template v-if="role === 'reviewer' && r.Status === 'pending'"
            ><button @click="command('approve', r.ID)">{{ t("批准") }}</button>
            <button @click="command('reject', r.ID)">
              {{ t("拒绝") }}
            </button></template
          >
          <template v-if="role === 'operator' && r.Status === 'approved'"
            ><button v-if="cohort" @click="rollout(r)">
              {{ active(r) ? t("回退灰度实例") : t("分配灰度版本") }} ·
              {{ cohort }}</button
            ><button @click="command('activate', r.ID)">
              {{ t("激活此版本") }}
            </button>
            <button
              v-for="key in [
                'service/' + r.Service,
                'tool/' + r.Service + '/' + r.Tool,
              ]"
              @click="toggle(key)"
            >
              {{ s.Blocked[key] ? t("恢复") : t("停用") }} {{ key }}
            </button></template
          >
          <button v-if="active(r)" @click="copy(r)">
            {{ t("复制接入示例") }}
          </button>
        </article>
      </template>
      <template v-if="page === '服务订阅'">
        <form
          v-if="role === 'user' || role === 'author'"
          @submit.prevent="subscribe"
        >
          <select
            required
            v-model="grant.Instance"
            @change="
              grant.Release = '';
              run(load);
            "
          >
            <option value="">{{ t("选择实例") }}</option>
            <option v-for="(_, id) in s.Devices">{{ id }}</option></select
          ><select
            required
            v-model="grant.Release"
            @change="grant.Account = ''"
          >
            <option value="">{{ t("生效能力") }}</option>
            <option
              v-for="r in Object.values(s.Releases).filter(
                (x) =>
                  data?.portal[x.ID] &&
                  (role !== 'user' || x.Operation !== 'create'),
              )"
              :value="r.ID"
            >
              {{ r.Service }} / {{ r.Tool }}
            </option></select
          ><select required v-model="grant.Account">
            <option value="">{{ t("业务账号") }}</option>
            <option v-for="id in availableAccounts">{{ id }}</option></select
          ><select v-model="grant.Action">
            <option value="both">{{ t("发现和调用") }}</option>
            <option value="discover">{{ t("仅发现") }}</option>
            <option value="invoke">{{ t("仅调用") }}</option></select
          ><label v-if="role === 'author'"
            ><input type="checkbox" v-model="grant.Deny" />{{
              t("禁止")
            }}</label
          ><button>
            {{ role === "user" ? t("申请委托") : t("申请订阅") }} · 24h
          </button>
        </form>
        <article v-if="grant.Instance">
          <h2>{{ t("实例目录") }} · {{ grant.Instance }}</h2>
          <p v-for="(item, id) in data.portal">
            {{ s.Releases[id]?.Service }} / {{ s.Releases[id]?.Tool }} ·
            {{
              item.status === "available"
                ? t("可申请")
                : item.status === "pending"
                  ? t("申请中")
                  : t("已订阅")
            }}
            · {{ item.discover ? t("可发现") : t("不可发现") }} ·
            {{ item.invoke ? t("可调用") : t("不可调用") }}
          </p>
        </article>
        <article v-if="role === 'reviewer' && selectedReviews.length">
          <b>{{ t("已选复审申请") }} · {{ selectedReviews.length }} / 50</b>
          <p>
            {{ t("目标修订") }} {{ revisions.length }} / 8
            <span v-for="rev in revisions" :key="rev"
              ><br /><code>{{ rev }}</code> ×
              {{
                selectedReviews.filter((id) => reviewTargets[id] === rev).length
              }}</span
            >
          </p>
          <button :disabled="busy" @click="previewReviews">
            {{ t("复审影响分析") }}
          </button>
          <section v-if="preview" aria-live="polite">
            <p>
              {{ t(riskLabels[preview.decision.risk]) }} ·
              {{ t(stageLabels[preview.decision.stage]) }}
            </p>
            <p>
              {{ t("复审策略") }} {{ preview.decision.policy.slice(0, 12) }}
              <span v-if="preview.decision.required === 2">
                · {{ t("首审有效期（分钟）") }}
                {{ preview.decision.voteMinutes }}</span
              >
            </p>
            <b
              >{{ t("关联实例数") }} {{ preview.instances }} ·
              {{ t("关联账号数") }} {{ preview.accounts }}</b
            >
            <p>
              {{
                t(
                  preview.localApprovalAllowed
                    ? "本地校验通过，提交时重新校验"
                    : "当前选择未通过批准校验",
                )
              }}
            </p>
            <details
              v-for="pair in preview.pairs"
              :key="pair.diff.base + pair.target"
            >
              <summary>
                {{ t(riskLabels[pair.risk]) }} · {{ pair.system }} /
                {{ pair.tool }} · {{ t("已选复审申请") }} {{ pair.selected }} ·
                {{ t("灰度实例数") }} {{ pair.canary }} · {{ t("写入授权数") }}
                {{ pair.writes }}
              </summary>
              <p>
                {{ t("目标修订") }} <code>{{ pair.target }}</code>
              </p>
              <p v-if="pair.remote">{{ t("批准时核对远程契约") }}</p>
              <ContractImpact :report="pair.diff" />
            </details>
          </section>
          <button
            :disabled="
              busy || !reason.trim() || preview?.localApprovalAllowed === false
            "
            @click="reviewBatch('batchReapprove')"
          >
            {{ t("批量批准") }}
          </button>
          <button
            :disabled="busy || !reason.trim()"
            @click="reviewBatch('batchRefuse')"
          >
            {{ t("批量拒绝") }}
          </button>
          <button :disabled="busy" @click="selectedReviews = []">
            {{ t("清空选择") }}
          </button>
        </article>
        <article v-for="(g, id) in s.Grants" :key="id">
          <label
            v-if="role === 'reviewer' && g.reviewOf && g.Status === 'pending'"
          >
            <input
              type="checkbox"
              v-model="selectedReviews"
              :value="id"
              :disabled="
                busy ||
                g.Author === data.actor.ID ||
                (revisions.length >= 8 && !revisions.includes(g.Release)) ||
                (selectedReviews.length >= 50 && !selectedReviews.includes(id))
              "
            />
            {{ t("选择复审申请") }} · {{ g.Instance }}
          </label>
          <b
            >{{ g.Instance }} → {{ s.Releases[g.Release]?.Service }} /
            {{ s.Releases[g.Release]?.Tool }}</b
          >
          <em>{{ t(labels[g.Status] ?? g.Status) }}</em>
          <strong v-if="s.Releases[g.Release]?.Status === 'quarantined'">
            · {{ t("已隔离") }}</strong
          >
          <p v-if="g.reviewVote && g.Status === 'pending'">
            {{ t("首审批次") }}
            <code>{{ g.reviewVote.selection.slice(0, 12) }}</code> ·
            {{ t("首审到期") }}
            {{ new Date(g.reviewVote.until * 1000).toLocaleString() }}
          </p>
          <details v-if="g.reviewOf">
            <summary>
              {{ t("订阅重新审批") }} · {{ t("原订阅") }}
              <code>{{ g.reviewOf }}</code>
            </summary>
            <p>
              {{ t("原修订") }} <code>{{ s.Grants[g.reviewOf]?.Release }}</code>
            </p>
            <pre>{{
              JSON.stringify(
                s.Releases[s.Grants[g.reviewOf]?.Release ?? ""]?.contract,
                null,
                2,
              )
            }}</pre>
            <p>
              {{ t("目标修订") }} <code>{{ g.Release }}</code>
            </p>
            <pre>{{
              JSON.stringify(s.Releases[g.Release]?.contract, null, 2)
            }}</pre>
          </details>
          <p>
            {{ g.Author }} · {{ g.Account }} ·
            {{ g.Deny ? t("禁止") : t("允许") }} {{ g.Action }} ·
            {{ new Date(g.Expires * 1000).toLocaleString() }}
          </p>
          <template v-if="role === 'reviewer' && g.Status === 'pending'"
            ><button
              v-if="g.reviewOf"
              :disabled="
                busy ||
                g.Author === data.actor.ID ||
                s.Releases[g.Release]?.Author === data.actor.ID ||
                s.Releases[g.Release]?.Status !== 'approved' ||
                g.Expires <= Date.now() / 1000
              "
              @click="
                command('reapprove', id, { Grant: { Release: g.Release } })
              "
            >
              {{ t("批准新修订订阅") }}
            </button>
            <button v-else @click="command('grant', id)">
              {{ t("批准") }}
            </button>
            <button @click="command('refuse', id)">
              {{ t("拒绝") }}
            </button></template
          ><button v-if="role === 'operator'" @click="command('revoke', id)">
            {{ t("撤销") }}</button
          ><button v-if="role === 'user'" @click="command('withdraw', id)">
            {{ t("收回委托") }}
          </button>
        </article>
      </template>
      <Standard
        :lease-monitor="data.leaseMonitor ?? false"
        :documents="data.documents ?? {}"
        :policies="s.Policies ?? {}"
        v-if="['审批与任务', '审计记录', '工作台', '标准工具'].includes(page)"
        :key="page + data.actor.ID + generation"
        :actor="data.actor"
        :page="page"
        :api="request"
        :reason="reason"
        :version="s.Version"
        @releases="page = '能力发布'"
        @refresh="run(load)"
      /></main
  ></template>
</template>
