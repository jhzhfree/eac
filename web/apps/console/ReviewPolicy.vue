<script setup lang="ts">
import { ref } from "vue";
import { t } from "./i18n";

const fields = ["minimum", "additive", "canary", "remote", "dualFrom"] as const;
const grades = ["low", "medium", "high"] as const;
type Level = (typeof grades)[number];
type Rules = Record<(typeof fields)[number], Level> & {
  voteMinutes: number;
  systems: Record<string, Level>;
};
type Revision = { id: string; rules: Rules; author: string; reviewer?: string };
export interface ReviewPolicyView {
  active: Revision;
  pending?: Revision;
  previous?: Revision;
}
const props = defineProps<{
  policy: ReviewPolicyView;
  role: string;
  busy: boolean;
}>();
const emit = defineEmits<{
  command: [action: string, id: string, fields: object];
}>();
const labels = {
  minimum: "全局风险下限",
  additive: "增量变更",
  canary: "灰度发布",
  remote: "远程契约",
  dualFrom: "双人审批起点",
};
const names = { low: "低风险", medium: "中风险", high: "高风险" };
const draft = ref({ ...props.policy.active.rules });
function entries(rules: Rules) {
  return Object.entries(rules.systems).map(([code, level]) => ({
    code,
    level,
  }));
}
const systems = ref(entries(draft.value));
const reason = ref("");
function previous() {
  if (!props.policy.previous) return;
  draft.value = { ...props.policy.previous.rules };
  systems.value = entries(draft.value);
}
function submit(action: string) {
  if (props.busy || !reason.value.trim()) return;
  const meta = { Reason: reason.value.trim() };
  if (action === "Draft") {
    const codes = systems.value.map((s) => s.code.trim());
    if (new Set(codes).size !== codes.length || codes.includes("")) {
      alert(t("请检查系统代码是否为空或重复"));
      return;
    }
    const rules = {
      ...draft.value,
      systems: Object.fromEntries(
        systems.value.map((s) => [s.code.trim(), s.level]),
      ),
    };
    emit("command", "reviewPolicyDraft", props.policy.active.id, {
      ...meta,
      reviewRules: rules,
    });
    return;
  }
  if (
    props.policy.pending &&
    confirm(
      t("确认执行") +
        " " +
        action +
        " · " +
        props.policy.pending.id.slice(0, 12),
    )
  )
    emit("command", "reviewPolicy" + action, props.policy.pending.id, meta);
}
</script>
<template>
  <details>
    <summary>{{ t("复审策略管理") }}</summary>
    <article
      v-for="rev in [policy.active, policy.pending].filter(
        (v): v is Revision => !!v,
      )"
      :key="rev.id"
    >
      <b
        >{{
          t(
            rev.id === policy.active.id
              ? "当前策略"
              : rev.reviewer
                ? "等待启用"
                : "等待审核",
          )
        }}
        · {{ rev.id.slice(0, 12) }}</b
      >
      <p v-if="rev.author">
        {{ t("提交人") }} {{ rev.author }} · {{ t("审核人") }}
        {{ rev.reviewer || "—" }}
      </p>
      <p v-for="key in fields" :key="key">
        {{ t(labels[key]) }} · {{ t(names[rev.rules[key]]) }}
      </p>
      <p>{{ t("首审有效期（分钟）") }} {{ rev.rules.voteMinutes }}</p>
      <p v-for="(level, code) in rev.rules.systems" :key="code">
        {{ code }} · {{ t(names[level]) }}
      </p>
    </article>
    <form v-if="role !== 'auditor'" @submit.prevent>
      <fieldset :disabled="busy">
        <template v-if="role === 'author' && !policy.pending">
          <button v-if="policy.previous" type="button" @click="previous">
            {{ t("载入上一版") }}
          </button>
          <label v-for="key in fields" :key="key"
            >{{ t(labels[key]) }}
            <select v-model="draft[key]">
              <option
                v-for="g in grades"
                :key="g"
                :value="g"
                :disabled="
                  g === 'low' && (key === 'remote' || key === 'canary')
                "
              >
                {{ t(names[g]) }}
              </option>
            </select></label
          >
          <label
            >{{ t("首审有效期（分钟）")
            }}<input
              type="number"
              min="1"
              max="30"
              required
              v-model.number="draft.voteMinutes"
          /></label>
          <div v-for="(item, i) in systems" :key="i">
            <label
              >{{ t("系统代码") }}<input v-model="item.code" required
            /></label>
            <label
              >{{ t("系统风险下限")
              }}<select v-model="item.level">
                <option v-for="g in grades" :key="g" :value="g">
                  {{ t(names[g]) }}
                </option>
              </select></label
            >
            <button type="button" @click="systems.splice(i, 1)">
              {{ t("移除系统规则") }}
            </button>
          </div>
          <button
            type="button"
            @click="systems.push({ code: '', level: 'high' })"
          >
            {{ t("增加系统规则") }}
          </button>
        </template>
        <label
          >{{ t("策略变更原因")
          }}<input v-model="reason" required maxlength="160"
        /></label>
        <button
          v-if="role === 'author' && !policy.pending"
          type="button"
          :disabled="!reason.trim()"
          @click="submit('Draft')"
        >
          {{ t("提交复审策略") }}
        </button>
        <template v-if="role === 'reviewer' && policy.pending">
          <button
            v-if="!policy.pending.reviewer"
            type="button"
            :disabled="!reason.trim()"
            @click="submit('Approve')"
          >
            {{ t("批准复审策略") }}
          </button>
          <button
            type="button"
            :disabled="!reason.trim()"
            @click="submit('Reject')"
          >
            {{ t("驳回复审策略") }}
          </button>
        </template>
        <button
          v-if="role === 'operator' && policy.pending?.reviewer"
          type="button"
          :disabled="!reason.trim()"
          @click="submit('Activate')"
        >
          {{ t("启用复审策略") }}
        </button>
      </fieldset>
    </form>
  </details>
</template>
