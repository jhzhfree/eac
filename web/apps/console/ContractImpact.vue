<script lang="ts">
export interface Analysis {
  reason: string;
  risk: string;
  base: string;
  at: string;
  total: number;
  impact: {
    active: boolean;
    canary: number;
    grants: number;
    pending: number;
    instances: number;
    accounts: number;
    openCalls?: number;
  };
  changes: {
    path: string;
    kind: string;
    risk: string;
    before?: string;
    after?: string;
  }[];
}
</script>
<script setup lang="ts">
import { t } from "./i18n";
defineProps<{ report: Analysis | undefined }>();
const messages: Record<string, string> = {
  candidate: "候选版本对比",
  sourceChanged: "来源配置变化",
  documentRejected: "文档不可用或超限",
  invalidContract: "契约解析失败",
  operationRemoved: "操作已移除",
  contractChanged: "上游契约变化",
  breaking: "可能不兼容",
  review: "需要复核",
  additive: "兼容性扩展",
  unchanged: "无字段变化",
  unknown: "无法判定",
  added: "新增字段",
  removed: "移除字段",
  modified: "修改字段",
};
function label(key: string) {
  return t(messages[key] ?? key);
}
</script>
<template>
  <section v-if="report" class="impact">
    <strong>{{ t("契约影响评估") }} · {{ label(report.risk) }}</strong>
    <p>
      {{ label(report.reason) }} · {{ new Date(report.at).toLocaleString() }}
    </p>
    <p>
      {{ t("基准修订") }} <code>{{ report.base }}</code>
    </p>
    <p>
      {{ report.impact.active ? t("基准为主版本") : t("基准非主版本") }} ·
      {{ t("灰度实例数") }} {{ report.impact.canary }}
    </p>
    <p>
      {{ t("关联实例数") }} {{ report.impact.instances }} ·
      {{ t("关联账号数") }} {{ report.impact.accounts }} ·
      {{ t("有效期内授权数") }} {{ report.impact.grants }} ·
      {{ t("待审订阅数") }} {{ report.impact.pending }}
    </p>
    <p v-if="report.impact.openCalls !== undefined">
      {{ t("隔离时未结调用数") }} {{ report.impact.openCalls }}
    </p>
    <details v-if="report.total">
      <summary>
        {{ t("查看字段差异") }} · {{ report.changes.length }} /
        {{ report.total }}
      </summary>
      <ul>
        <li v-for="item in report.changes" :key="item.path">
          <code>{{ item.path }}</code> {{ label(item.kind) }} ·
          {{ label(item.risk) }}
          <span v-if="item.before || item.after"
            >{{ item.before ?? "—" }} → {{ item.after ?? "—" }}</span
          >
        </li>
      </ul>
    </details>
  </section>
</template>
<style scoped>
.impact {
  border-inline-start: 3px solid currentColor;
  padding-inline-start: 1rem;
  overflow-wrap: anywhere;
}
.impact li {
  margin-block: 0.45rem;
}
</style>
