<script setup lang="ts">
import { computed, ref, onMounted } from "vue";
type Index<T> = Record<string, T>;
interface Release {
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
interface Snapshot {
  reviews: Index<unknown>;
  portal: Index<{ status: string; discover: boolean; invoke: boolean }>;
  actor: { Role: string; ID: string };
  metrics: Index<number>;
  accounts: Index<{ project: string; write: boolean }>;
  connector: { Endpoint: string; Environment: string; Zone: string };
  state: {
    Version: number;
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
  };
}
type EventRow = {
  seq: number;
  at: string;
  actor: string;
  action: string;
  target: string;
  detail: unknown;
};
const data = ref<Snapshot>(),
  events = ref<EventRow[]>([]),
  s = computed(() => data.value?.state),
  role = computed(() => data.value?.actor.Role);
const page = ref("工作台"),
  token = ref(""),
  error = ref(""),
  note = ref(""),
  secret = ref(""),
  busy = ref(false),
  filter = ref(""),
  offset = ref(0);
const reason = ref("试点配置"),
  system = ref({ Name: "", Owner: "", Code: "", Category: "ITSM" }),
  device = ref({
    App: "",
    Agent: "",
    Organization: "",
    Owner: "",
    Platform: "",
    Client: "",
    Subject: "",
  }),
  deviceId = ref("");
const manifest = ref({
  Service: "",
  Tool: "",
  System: "",
  Operation: "list",
  Description: "",
  Tag: "",
});
const grant = ref({
  Instance: "",
  Release: "",
  Account: "",
  Action: "both",
  Deny: false,
});
const tabs = computed(() => [
  "工作台",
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
  if (r.status === 401) data.value = undefined;
  if (!r.ok)
    throw Error(
      (
        {
          401: "登录凭证无效或已过期",
          403: "权限不足或状态不允许",
          409: "版本冲突，请刷新后重试",
          400: "检查必填字段、编号和环境配置",
        } as Index<string>
      )[r.status] ?? "服务暂不可用",
    );
  return r.status === 204 ? null : r.json();
}
function testRelease(r: Release) {
  run(async () => {
    const Input =
      r.Operation === "list"
        ? { page: 0 }
        : { title: "示例工单", key: "validate" };
    const report = await request("/admin/v1/validate", { ID: r.ID, Input });
    note.value = "模拟测试通过 · 未调用业务系统 · " + JSON.stringify(report);
  });
}
async function load() {
  const v = await request(
    "/admin/v1/state?instance=" + encodeURIComponent(grant.value.Instance),
  );
  if (!v || typeof v !== "object" || !("state" in v) || !("actor" in v))
    throw Error("数据格式错误");
  data.value = v as Snapshot;
  if (role.value === "auditor")
    events.value = (await request("/admin/v1/events")) as EventRow[];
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
    error.value = e instanceof Error ? e.message : "加载失败";
  } finally {
    busy.value = false;
  }
}
function command(Action: string, ID = "", fields: object = {}) {
  if (
    ["block", "revoke", "rotate", "revokeKey", "activate", "grant"].includes(
      Action,
    ) &&
    !confirm("确认执行 " + Action + " · " + ID + "？")
  )
    return;
  run(async () => {
    const out = (await request("/admin/v1/commands", {
      Action,
      ID,
      Reason: reason.value,
      Version: s.value?.Version,
      ...fields,
    })) as { invitation?: string; value?: string };
    secret.value = out.invitation ?? out.value ?? "";
    note.value = "已保存";
    await load();
  });
}
function toggle(key: string) {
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
    note.value = "只读探测成功 · " + Account;
  });
}
async function logout() {
  await request("/auth/logout", {});
  location.reload();
}
function active(r: Release) {
  return s.value?.Active[r.Service + "/" + r.Tool] === r.ID;
}
function copy(r: Release) {
  run(async () => {
    await navigator.clipboard.writeText(
      JSON.stringify({
        url: location.origin + "/mcp/" + r.Service,
        transport: "streamable-http",
        tool: r.Tool,
        arguments:
          r.Operation === "list"
            ? { page: 0 }
            : { title: "示例", key: "unique_key" },
      }),
    );
    note.value = "已复制接入示例";
  });
}
onMounted(() => {
  if (!location.hash) load().catch(() => {});
});
</script>
<template>
  <main v-if="!data || !s" class="login">
    <form @submit.prevent="run(load)">
      <b class="brand">EAC</b>
      <h1>企业连接控制台</h1>
      <p>使用企业身份管理 Agent 与业务系统的访问权限。</p>
      <a href="/auth/login">通过 Casdoor 登录 →</a>
      <details>
        <summary>本地试点登录</summary>
        <input
          v-model="token"
          type="password"
          placeholder="输入角色密钥"
          autocomplete="off"
          required
        /><button :disabled="busy">进入控制台</button>
      </details>
      <p class="error">{{ error }}</p>
    </form>
  </main>
  <template v-else>
    <aside>
      <b class="brand">EAC</b><small>企业连接与治理</small>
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
          {{ tab }}
        </button>
      </nav>
      <small>V0.1 · 单企业试点</small>
    </aside>
    <main class="workspace">
      <header>
        <h1>{{ page }}</h1>
        <span
          >{{ titles[data.actor.Role] }} ·
          {{ data.connector.Environment }}</span
        ><button @click="run(load)">刷新</button
        ><button @click="logout">退出</button>
      </header>
      <p v-if="error" class="error">{{ error }}</p>
      <p v-if="note">{{ note }}</p>
      <article v-if="secret">
        仅展示一次，请安全保存 <code>{{ secret }}</code>
        <button @click="secret = ''">关闭</button>
      </article>
      <label v-if="page !== '工作台' && page !== '审计记录'"
        >操作原因 <input v-model="reason" maxlength="160"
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
            {{ k }}<strong>{{ n }}</strong>
          </article>
        </div>
        <article>
          <h2>调用结果</h2>
          <div class="cards">
            <div
              v-for="(n, k) in {
                成功: data.metrics.success,
                失败或拒绝: data.metrics.failed,
                处理中: data.metrics.running,
                待对账: data.metrics.unknown,
              }"
            >
              {{ k }}<strong>{{ n }}</strong>
            </div>
          </div>
        </article>
        <article>
          <h2>工单连接器 · {{ data.connector.Zone }}</h2>
          <p>{{ data.connector.Endpoint }} · GET /tickets · POST /tickets</p>
          <p v-for="(a, id) in data.accounts">
            {{ id }} / {{ a.project }} · {{ a.write ? "允许写入" : "只读" }}
            <button v-if="role === 'reviewer'" @click="probe(id)">
              只读探测
            </button>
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
                Zone: data.connector.Zone,
              },
            })
          "
        >
          <input v-model="system.Code" required placeholder="系统编号" /><input
            v-model="system.Name"
            placeholder="系统名称"
            required
          /><input v-model="system.Owner" required placeholder="负责人" /><input
            v-model="system.Category"
            required
            placeholder="分类"
          /><button>登记系统</button>
        </form>
        <input
          v-model="filter"
          @input="offset = 0"
          placeholder="搜索编号、名称或负责人"
        />
        <button :disabled="!offset" @click="offset -= 10">上一页</button>
        <button :disabled="offset + 10 >= systems.length" @click="offset += 10">
          下一页
        </button>
        <article v-for="x in systems.slice(offset, offset + 10)">
          <b>{{ x.Name }} · {{ x.Code }}</b> / {{ x.Category }} /
          {{ x.Owner }} / {{ x.Environment }}
          <button
            v-if="role === 'operator'"
            @click="toggle('system/' + x.Code)"
          >
            {{ s.Blocked["system/" + x.Code] ? "恢复" : "停用" }}
          </button>
        </article>
      </template>
      <template v-if="page === '实例身份'">
        <form
          v-if="role === 'operator'"
          @submit.prevent="command('invite', deviceId, { Device: device })"
        >
          <input v-model="deviceId" placeholder="实例 ID" required /><input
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
            :placeholder="label"
          /><button>生成邀请</button>
        </form>
        <article v-for="(x, id) in s.Devices">
          <b>{{ id }} · {{ x.Agent }}</b> / {{ x.App }} / {{ x.Owner }} /
          {{ x.Organization }}
          <p>
            {{
              s.Blocked["device/" + id]
                ? "已停用"
                : x.Credential.Expiry
                  ? "API Key 到期 " +
                    new Date(x.Credential.Expiry * 1000).toLocaleString()
                  : "待注册或密钥已撤销"
            }}
          </p>
          <template v-if="role === 'operator'"
            ><button @click="toggle('device/' + id)">
              {{ s.Blocked["device/" + id] ? "恢复" : "停用" }}
            </button>
            <button @click="command('rotate', id)">轮换</button>
            <button @click="command('revokeKey', id)">
              吊销 API Key
            </button></template
          >
        </article>
      </template>
      <template v-if="page === '能力发布'">
        <form
          v-if="role === 'author'"
          @submit.prevent="command('candidate', '', { Manifest: manifest })"
        >
          <select required v-model="manifest.System">
            <option value="">关联系统</option>
            <option v-for="x in s.Systems">{{ x.Code }}</option></select
          ><input
            v-model="manifest.Service"
            placeholder="服务"
            required
          /><input v-model="manifest.Tool" placeholder="工具" required /><select
            v-model="manifest.Operation"
          >
            <option value="list">R0 查询</option>
            <option value="create">R1 创建</option></select
          ><input
            v-model="manifest.Description"
            placeholder="工具描述"
            required
          /><input v-model="manifest.Tag" placeholder="标签" /><button>
            提交审核
          </button>
        </form>
        <article v-for="r in s.Releases">
          <b>{{ r.Service }} / {{ r.Tool }} · {{ r.Operation }}</b>
          <em>{{ active(r) ? "已激活" : labels[r.Status] }}</em>
          <p>{{ r.System }} · {{ r.Description }} · {{ r.Author }}</p>
          <code>{{ r.ID }}</code>
          <details>
            <summary>审核契约、目标和版本差异</summary>
            <pre>{{ JSON.stringify(data.reviews[r.ID], null, 2) }}</pre>
            <button
              v-if="role === 'author' || role === 'reviewer'"
              @click="testRelease(r)"
            >
              模拟测试
            </button>
          </details>
          <template v-if="role === 'reviewer' && r.Status === 'pending'"
            ><button @click="command('approve', r.ID)">批准</button>
            <button @click="command('reject', r.ID)">拒绝</button></template
          >
          <template v-if="role === 'operator' && r.Status === 'approved'"
            ><button @click="command('activate', r.ID)">激活此版本</button>
            <button
              v-for="key in [
                'service/' + r.Service,
                'tool/' + r.Service + '/' + r.Tool,
              ]"
              @click="toggle(key)"
            >
              {{ s.Blocked[key] ? "恢复" : "停用" }} {{ key }}
            </button></template
          >
          <button v-if="active(r)" @click="copy(r)">复制接入示例</button>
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
            <option value="">选择实例</option>
            <option v-for="(_, id) in s.Devices">{{ id }}</option></select
          ><select required v-model="grant.Release">
            <option value="">生效能力</option>
            <option
              v-for="r in Object.values(s.Releases).filter(
                (x) =>
                  data?.portal[x.ID] &&
                  (role !== 'user' || x.Operation === 'list'),
              )"
              :value="r.ID"
            >
              {{ r.Service }} / {{ r.Tool }}
            </option></select
          ><select required v-model="grant.Account">
            <option value="">业务账号</option>
            <option v-for="(_, id) in data.accounts">{{ id }}</option></select
          ><select v-model="grant.Action">
            <option value="both">发现和调用</option>
            <option value="discover">仅发现</option>
            <option value="invoke">仅调用</option></select
          ><label v-if="role === 'author'"
            ><input type="checkbox" v-model="grant.Deny" />禁止</label
          ><button>
            {{ role === "user" ? "申请只读委托" : "申请订阅" }} · 24h
          </button>
        </form>
        <article v-if="grant.Instance">
          <h2>实例目录 · {{ grant.Instance }}</h2>
          <p v-for="(item, id) in data.portal">
            {{ s.Releases[id]?.Service }} / {{ s.Releases[id]?.Tool }} ·
            {{
              item.status === "available"
                ? "可申请"
                : item.status === "pending"
                  ? "申请中"
                  : "已订阅"
            }}
            · {{ item.discover ? "可发现" : "不可发现" }} ·
            {{ item.invoke ? "可调用" : "不可调用" }}
          </p>
        </article>
        <article v-for="(g, id) in s.Grants">
          <b
            >{{ g.Instance }} → {{ s.Releases[g.Release]?.Service }} /
            {{ s.Releases[g.Release]?.Tool }}</b
          >
          <em>{{ labels[g.Status] }}</em>
          <p>
            {{ g.Author }} · {{ g.Account }} · {{ g.Deny ? "禁止" : "允许" }}
            {{ g.Action }} · {{ new Date(g.Expires * 1000).toLocaleString() }}
          </p>
          <template v-if="role === 'reviewer' && g.Status === 'pending'"
            ><button @click="command('grant', id)">批准</button>
            <button @click="command('refuse', id)">拒绝</button></template
          ><button v-if="role === 'operator'" @click="command('revoke', id)">
            撤销</button
          ><button v-if="role === 'user'" @click="command('withdraw', id)">
            收回委托
          </button>
        </article>
      </template>
      <template v-if="page === '审计记录'"
        ><article v-for="e in events">
          <b>{{ e.action }} · {{ e.actor }}</b>
          <small>{{ e.at }}</small><code>{{ e.target }}</code>
          <details>
            <summary>查看审计详情</summary>
            {{ e.detail }}
          </details>
        </article></template
      >
    </main>
  </template>
</template>
