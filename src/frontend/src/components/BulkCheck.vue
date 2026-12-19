<template>
    <section class="batch-workspace">
        <header class="page-heading page-heading-actions">
            <div>
                <h1>批量任务</h1>
                <p v-if="!task || !$q.screen.lt.sm">上传域名清单后由服务器持续查询。可随时返回查看进度、暂停或导出结果。</p>
            </div>
            <q-btn outline no-caps color="primary" icon="refresh" label="刷新列表" :loading="refreshing" @click="refresh(true)" />
        </header>
        <q-banner v-if="error" class="bg-red-1 text-negative q-mb-md rounded-borders" role="alert"
            >{{ error }}<template #action><q-btn flat no-caps label="关闭提示" @click="error = ''" /></template
        ></q-banner>
        <q-banner v-if="refreshError" class="bg-red-1 text-negative q-mb-md rounded-borders" role="alert"
            >{{ refreshError }}<template #action><q-btn flat no-caps label="重试刷新" @click="refresh(true)" /></template
        ></q-banner>

        <q-card flat class="workspace-card batch-create">
            <q-expansion-item label="新建查询任务" icon="add_circle_outline" v-model="createOpen" @show="formTouched = true" header-class="section-label">
                <q-separator />
                <q-form @submit.prevent="createTask" class="batch-form">
                    <div class="batch-input-grid">
                    <q-file
                        outlined
                        v-model="file"
                        accept=".txt,text/plain"
                        label="选择域名 TXT 文件"
                        hint="每行一个域名，最多 100 万行，文件不超过 50 MB。"
                        clearable
                        :disable="creating"
                    >
                        <template #prepend><q-icon name="upload_file" /></template>
                    </q-file>
                    <WhoisSelection v-model:queryType="mode" :disable="creating" />
                    </div>
                    <details class="batch-advanced"><summary>任务名称、原文留存和查询参数</summary>
                        <div v-if="hasFeature('evidence')" class="batch-input-grid q-mt-md">
                            <q-input dense outlined maxlength="80" label="任务名称（可选）" v-model="taskName" :disable="creating"/>
                            <q-select dense outlined label="原始响应" v-model="evidence" :disable="creating" emit-value map-options :options="evidenceOptions" />
                        </div>
                        <p v-if="evidence !== 'all'" class="text-caption text-deep-orange-10 q-mt-sm">本任务省略的原文将无法补回，结构化结果仍然保留。</p>
                    <div class="batch-options">
                        <q-input
                            outlined
                            dense
                            type="number"
                            v-model.number="concurrency"
                            label="并发数"
                            :placeholder="'自动（默认 ' + Math.min(15, cap) + '）'" :hint="settings.bulkCheckConcurrencyLimit ? '服务器上限 ' + cap : '以服务器上限为准'"
                            stack-label
                            min="1"
                            :max="cap"
                        />
                        <q-input outlined dense type="number" v-model.number="timeout" label="单域名总时限 / 秒" min="1" max="120" />
                        <q-input outlined dense type="number" v-model.number="retries" label="瞬时失败重试次数" min="0" max="5" />
                    </div>
                    </details>
                    <div class="form-action-bar"><span class="action-summary">{{ file ? file.name : "尚未选择文件" }}</span>
                        <q-btn unelevated no-caps color="primary" type="submit" icon="play_arrow" label="创建并启动任务" :disable="!file" :loading="creating" />
                    </div>
                </q-form>
            </q-expansion-item>
        </q-card>

        <p v-if="missingIDs.length" role="alert" class="settings-warning">已跳过缺失的任务记录，请核对备份。{{ missingIDs.join("、") }}</p>
        <q-card flat class="workspace-card batch-history-card">
            <div class="batch-history" role="group" aria-label="任务历史">
                <q-select
                    outlined
                    dense
                    v-model="selectedID"
                    :disable="acting || tasks.length === 0"
                    :options="taskOptions"
                    :display-value="historyLabel"
                    emit-value
                    map-options
                    label="任务历史"
                    @update:model-value="loadSelected"
                />
                <q-btn
                    flat
                    dense
                    icon="chevron_left"
                    aria-label="上一页任务"
                    :disable="historyOffset === 0"
                    @click="changeHistoryPage(historyOffset - 100)"
                />
                <q-btn
                    flat
                    dense
                    icon="chevron_right"
                    aria-label="下一页任务"
                    :disable="historyNext < 0"
                    @click="changeHistoryPage(historyNext)"
                />
            </div>

            <div v-if="task && task.id === selectedID" class="q-mt-md">
                <q-separator class="q-mb-md" />
                <div class="task-title">
                    <q-badge :color="stateColors[task.state] || 'primary'" class="q-px-sm q-py-xs text-subtitle2">
                        {{ stateLabels[task.state] || task.state }}
                    </q-badge>
                    <strong v-if="task.name">{{ task.name }}</strong><code :title="task.id">{{ task.id.slice(0, 8) }}</code>
                    <q-btn dense flat round icon="link" aria-label="复制任务链接" @click="copyLink"><q-tooltip>复制任务链接</q-tooltip></q-btn>
                    <q-btn flat dense round size="sm" icon="content_copy" aria-label="复制任务 ID" @click="copyID">
                        <q-tooltip>复制任务 ID</q-tooltip>
                    </q-btn>
                    <q-btn v-if="task.parentTaskId" dense flat no-caps color="primary" @click="selectParent">
                        重查自 {{ task.parentTaskId.slice(0, 8) }}…
                    </q-btn>
                </div>
                <dl class="task-facts">
                    <div><dt>进度</dt><dd>{{ task.completed }} / {{ task.total }}（{{ progressPercent }}%）</dd></div>
                    <div><dt>方式</dt><dd>{{ modeLabels[task.mode] || task.mode }}</dd></div>
                    <div><dt>并发 / 时限</dt><dd>{{ task.effectiveConcurrency || task.concurrency }} / {{ task.timeout }} 秒</dd></div>
                    <div><dt>创建时间</dt><dd>{{ formatDateTime(task.createdAt) }}</dd></div>
                </dl>
                <div v-if="speedText" class="text-caption text-grey-8">{{ speedText }}</div>
                <q-linear-progress :value="task.total ? task.completed / task.total : 0" size="6px" rounded color="primary" aria-label="批量查询进度" />

                <div class="result-filter-row">
                    <q-input
                        dense
                        outlined
                        clearable
                        v-model="pageDomainFilter"
                        aria-label="搜索本页域名" placeholder="搜索本页域名…"
                        style="min-width: 200px; max-width: 260px"
                    >
                        <template #prepend><q-icon name="search" size="18px" /></template>
                    </q-input>
                    <div class="status-filters" role="group" :aria-label="globalFilter ? '筛选整批结果' : '筛选本页结果'">
                        <button type="button" :aria-pressed="pageStatusFilter === 'all'" @click="setStatus('all')">{{ globalFilter ? '整批已查' : '本页全部' }} <span>{{ globalFilter ? task.completed : results.length }}</span></button>
                        <button v-for="(label, key) in resultLabels" :key="key" type="button" :aria-pressed="pageStatusFilter === key"
                            @click="setStatus(pageStatusFilter === key ? 'all' : key)">
                            {{ label }} <span>{{ (globalFilter ? task.counts : pageCounts)[key] || 0 }}</span>
                        </button>
                    </div>
                </div>

                <q-banner v-if="task.error" class="bg-red-1 text-negative q-mb-md rounded-borders" role="alert">
                    {{ taskFailureMessages[task.error] || task.error }}
                    <details v-if="taskFailureMessages[task.error]" class="text-caption q-mt-xs">
                        <summary>查看原始信息</summary>{{ task.error }}
                    </details>
                </q-banner>

                <div class="task-actions">
                    <q-btn
                        v-if="['queued', 'running'].includes(task.state)"
                        outline
                        no-caps
                        color="primary"
                        label="暂停任务"
                        icon="pause"
                        :loading="acting"
                        @click="control('pause')"
                    />
                    <q-btn
                        v-if="['paused', 'failed'].includes(task.state)"
                        unelevated
                        no-caps
                        color="primary"
                        label="继续任务"
                        icon="play_arrow"
                        :loading="acting"
                        @click="control('resume')"
                    />
                    <q-btn
                        v-if="!['completed', 'canceled'].includes(task.state)"
                        flat
                        no-caps
                        color="negative"
                        icon="cancel"
                        label="取消任务"
                        :loading="acting"
                        @click="confirmCancel"
                    />
                    <q-btn
                        v-if="!['queued', 'running'].includes(task.state) && failedCount"
                        outline
                        no-caps
                        color="primary"
                        icon="replay"
                        :label="`重查整批异常 (${failedCount})`"
                        :loading="acting"
                        @click="control('retry')"
                    />
                    <q-btn
                        outline
                        no-caps
                        color="primary"
                        icon="download"
                        :label="`导出整批已有结果 (${task.completed})`"
                        :disable="!task.completed"
                        :loading="exporting"
                        @click="exportResults()"
                    />
                    <q-btn v-if="statusParam" outline color="primary" no-caps icon="filter_alt"
                        :label="'导出' + resultLabels[statusParam] + ' (' + (task.counts[statusParam] || 0) + ')'"
                        :disable="!task.counts[statusParam] || exporting" @click="exportResults(statusParam)" />
                    <q-btn v-if="task.parentTaskId && task.state === 'completed' && hasFeature('merge-csv')" outline color="primary" no-caps
                        icon="merge" label="合并导出原任务" :disable="exporting" @click="exportResults('', true)" />
                    <q-btn v-if="globalFilter && task.counts.not_found" flat color="primary" icon="fact_check" no-caps
                        :label="'转网页复核未找到 (' + task.counts.not_found + ')'" :loading="reviewing" @click="reviewCandidates" />
                    <q-btn v-if="exporting || reviewing" flat color="negative" label="停止读取" @click="transfer?.abort()" />
                </div>

                <q-checkbox v-if="hasFeature('registrar-csv')" v-model="includeRegistrar" dense :disable="exporting" label="普通 CSV 附加注册商列" class="text-caption q-mb-xs"/>
                <p class="text-caption text-grey-7 q-mb-sm">
                    本页显示 {{ filteredPageResults.length }} 条。{{ globalFilter ? "状态按整批筛选，关键词仅搜索本页。" : "筛选仅对本页生效。" }}导出与复核忽略本页关键词。未完成任务导出标注 partial。
                    <span v-if="task.evidence && task.evidence !== 'all'">{{ evidenceOptions.find(o => o.value === task.evidence)?.label }}。</span>
                    <span v-if="scanText" role="status">{{ scanText }}</span>
                </p>

                <q-table
                    flat
                    bordered
                    :rows="filteredPageResults"
                    :columns="columns"
                    :visible-columns="$q.screen.lt.sm ? ['domain', 'status'] : undefined"
                    aria-label="批量任务查询结果"
                    row-key="domain"
                    :pagination="{ rowsPerPage: 0 }"
                    hide-pagination
                    :hide-bottom="filteredPageResults.length > 0"
                    :loading="loadingResults"
                    loading-label="正在读取本页结果…"
                    :no-data-label="refreshError ? '本页结果未能加载，请重试刷新。' : '当前输入区间暂无匹配结果，可切换筛选或翻页查看。'"
                >
                    <template #body-cell-domain="props">
                        <q-td :props="props">
                            <div class="row items-center no-wrap q-gutter-xs">
                                <q-btn
                                    flat
                                    dense
                                    no-caps
                                    color="primary"
                                    icon-right="open_in_new"
                                    class="domain-mono"
                                    :label="props.row.domain"
                                    @click="openDetails(props.row)"
                                />
                                <q-badge v-if="props.row.viaProxy" outline color="indigo-7" class="q-px-xs">代理</q-badge>
                            </div>
                        </q-td>
                    </template>
                    <template #body-cell-status="props">
                        <q-td :props="props">
                            <q-badge outline :color="resultColors[props.row.status] || 'grey-8'" class="q-px-xs">
                                {{ resultLabels[props.row.status] || props.row.status }}
                            </q-badge>
                        </q-td>
                    </template>
                    <template #body-cell-expiryDate="props">
                        <q-td :props="props">{{ props.row.expiryDate ? props.row.expiryDate.slice(0, 10) : "—" }}</q-td>
                    </template>
                    <template #body-cell-domainStatus="props">
                        <q-td :props="props">{{ lifecycle(props.row) }}</q-td>
                    </template>
                    <template #body-cell-queryError="props">
                        <q-td :props="props">
                            <span v-if="props.row.queryError">
                                {{ formatQueryError(props.row.queryError, props.row.errorCode) }}
                                <q-tooltip v-if="formatQueryError(props.row.queryError, props.row.errorCode) !== props.row.queryError">{{ props.row.queryError }}</q-tooltip>
                            </span>
                            <span v-else class="text-grey-5">—</span>
                        </q-td>
                    </template>
                </q-table>

                <div class="result-pager">
                    <q-btn
                        flat
                        no-caps
                        icon="chevron_left"
                        :label="$q.screen.lt.sm ? '' : '上一页结果'" aria-label="上一页结果"
                        :disable="resultOffset === 0"
                        @click="changeResultPage(false)"
                    />
                    <span class="text-grey-8">{{ statusParam ? `第 ${resultOffsets.length} 页 · 命中 ${task.counts[statusParam] || 0} 条` : `输入 ${resultOffset + 1}–${nextResultOffset > resultOffset ? nextResultOffset : task.total} / ${task.total}` }}</span>
                    <q-btn
                        flat
                        no-caps
                        icon-right="chevron_right"
                        :label="$q.screen.lt.sm ? '' : '下一页结果'" aria-label="下一页结果"
                        :disable="nextResultOffset < 0"
                        @click="changeResultPage(true)"
                    />
                </div>
            </div>
            <p v-else-if="!refreshing && !refreshError" class="empty-state">
                {{ historyOffset ? "本页没有更多任务，请返回上一页。" : "还没有批量任务。请上传 TXT 文件创建任务，或通过 CLI / API / MCP 提交后在此查看。" }}
            </p>
        </q-card>

        <q-dialog :model-value="!!details" @update:model-value="details = null">
            <q-card class="result-detail">
                <q-card-section class="row items-center q-py-sm">
                    <h3 class="domain-mono">{{ details?.domain }}</h3>
                    <q-badge v-if="details?.status" :color="resultColors[details.status] || 'grey-8'" class="q-ml-sm">
                        {{ resultLabels[details.status] || details.status }}
                    </q-badge>
                    <q-badge v-if="details?.viaProxy" outline color="indigo-7" class="q-ml-xs">经由 SOCKS5 代理</q-badge>
                    <q-space />
                    <q-btn
                        flat
                        dense
                        no-caps
                        icon="content_copy"
                        label="复制原文"
                        color="primary"
                        class="q-mr-xs"
                        :disable="!details?.rawResponse"
                        @click="copyDetailRaw"
                    />
                    <q-btn flat round dense icon="close" aria-label="关闭详情" v-close-popup />
                </q-card-section>
                <q-separator />
                <q-card-section>
                    <div class="detail-meta text-body2 q-mb-sm">
                        <div><strong>查询来源：</strong>{{ details?.source || "—" }}（{{ details?.lookupType || "—" }}）</div>
                        <div><strong>查询时间：</strong>{{ formatDateTime(details?.queriedAt) }}</div>
                        <div v-if="details?.registrar"><strong>注册商</strong> {{ details.registrar }}</div>
                        <div v-if="details?.createdDate || details?.expiryDate">
                            <strong>注册 / 到期：</strong>{{ details?.createdDate || "—" }} → {{ details?.expiryDate || "—" }}
                        </div>
                        <div v-if="details && lifecycle(details) !== '—'">
                            <strong>生命周期</strong> {{ lifecycle(details) }}
                            <span v-if="details.rawDomainStatus?.length" class="text-grey-7">（{{ details.rawDomainStatus.join(", ") }}）</span>
                        </div>
                        <div v-if="details?.nameServer?.length"><strong>权威 DNS：</strong>{{ details.nameServer.join(", ") }}</div>
                    </div>
                    <q-banner v-if="details?.queryError" dense class="bg-orange-1 text-deep-orange-10 q-mb-sm rounded-borders">
                        <div>{{ formatQueryError(details.queryError, details.errorCode) }}</div>
                        <div v-if="formatQueryError(details.queryError, details.errorCode) !== details.queryError" class="text-caption text-grey-8 q-mt-xs">
                            原始信息：{{ details.queryError }}
                        </div>
                    </q-banner>
                    <q-banner v-if="detailError" dense rounded class="bg-red-1 text-negative" role="alert">
                        {{ detailError }}
                        <template #action><q-btn flat no-caps label="重试读取" @click="openDetails(details)" /></template>
                    </q-banner>
                    <div v-else-if="loadingDetail" class="raw-response-box" role="status"><q-spinner class="q-mr-xs" /> 正在读取原始响应…</div>
                    <p v-else-if="details?.rawResponseOmitted" class="text-grey-8">创建任务时选择了不保留此项原文。</p>
                    <RawResponse v-else :raw="details?.rawResponse || ''" />
                </q-card-section>
            </q-card>
        </q-dialog>
    </section>
</template>
<script setup>
import { watch, ref, computed, onMounted, onBeforeUnmount } from "vue";
import { useQuasar, copyToClipboard } from "quasar";
import { api } from "boot/axios";
import WhoisSelection from "./modules/WhoisSelection.vue";
import { useRoute, useRouter } from "vue-router";
import { useSettingStore } from "src/stores/settingStore";
import { useWebStore } from "src/stores/webStore";
import RawResponse from "./modules/RawResponse.vue";
import { readExport } from "src/utils/taskExport";
import { formatQueryError, formatDateTime, formatLifecycle as lifecycle } from "src/utils/formatError";
const $q = useQuasar();
const emit = defineEmits(["review"]);
const route = useRoute(), router = useRouter(), settings = useSettingStore(), web = useWebStore();
const cap = computed(() => Math.min(256, settings.bulkCheckConcurrencyLimit || 256));
const createOpen = ref(false), formTouched = ref(false), taskName = ref(""), evidence = ref("all");
const missingIDs = ref([]), historyNext = ref(-1), features = ref([]), speedText = ref("");
const hasFeature = (name) => features.value.includes(name);
const globalFilter = computed(() => hasFeature("status-filter"));
const statusParam = computed(() => globalFilter.value && pageStatusFilter.value !== "all" ? pageStatusFilter.value : "");
const evidenceOptions = [
    { value: "all", label: "保留全部原文" },
    { value: "exceptions", label: "仅保留未找到、未知和异常原文" },
    { value: "none", label: "仅保存结构化结果" }
];
const includeRegistrar = ref(false);
const reviewing = ref(false), scanText = ref(""), transfer = ref(null);
let lastResultKey = "", samples = [], firstLoad = true;
const retryKeys = new Map();
function linkedID() {
    return typeof route.query.task === "string" && route.query.task ? route.query.task : null;
}
const file = ref(null),
    mode = ref("whoisQuery"),
    concurrency = ref(""),
    timeout = ref(30),
    retries = ref(0);
const tasks = ref([]),
    task = ref(null),
    selectedID = ref(linkedID() || localStorage.getItem("powerwhois-task") || null),
    results = ref([]),
    details = ref(null),
    detailError = ref(""),
    loadingDetail = ref(false),
    pageStatusFilter = ref("all"),
    pageDomainFilter = ref("");
const error = ref(""),
    refreshError = ref(""),
    creating = ref(false),
    refreshing = ref(false),
    acting = ref(false),
    exporting = ref(false);
const resultOffsets = ref([0]),
    nextResultOffset = ref(-1);
const loadingResults = ref(false);
let resultRequest = 0, refreshRequest = 0, detailRequest = 0;
const historyOffset = ref(0),
    resultOffset = ref(0);
let timer,
    submissionKey = null,
    submissionBody = null,
    stopped = false;
const stateLabels = { queued: "等待执行", running: "查询中", paused: "已暂停", completed: "已完成", canceled: "已取消", failed: "任务失败，可继续" };
const stateColors = { queued: "blue-grey-7", running: "primary", paused: "amber-9", completed: "positive", canceled: "grey-7", failed: "negative" };
const taskFailureMessages = {
    "cannot verify task inputs and result counts; check Redis and the backup before resuming": "无法核对任务输入与已存结果的数量。请先检查 Redis 和任务备份，确认数据完整后再继续。",
    "task result count differs from input count; verify the backup before resuming": "已存结果数与任务输入数不一致。请先核对 Redis 中的任务数据与备份，确认完整后再继续。",
    "task storage or worker failed; completed results retained": "任务存储或执行进程发生错误，已完成的结果已保留。请先检查服务与 Redis，再继续任务。"
};
const modeLabels = { whoisQuery: "Whois (RDAP 优先)", whoisQueryWithProxy: "Whois + 代理", dnsQuery: "DNS", mixedQuery: "Mixed 混合" };
const resultLabels = { registered: "已注册", not_found: "未找到", unknown: "未知", timeout: "超时", error: "错误" };
const resultColors = { registered: "blue-8", not_found: "teal-8", unknown: "blue-grey-7", timeout: "deep-orange-8", error: "negative" };
const failedCount = computed(() => ["error", "timeout", "unknown"].reduce((n, k) => n + (task.value?.counts[k] || 0), 0));
const progressPercent = computed(() => (task.value?.total ? Math.round((task.value.completed / task.value.total) * 100) : 0));
const pageCounts = computed(() => {
    const counts = {};
    for (const row of results.value) counts[row.status] = (counts[row.status] || 0) + 1;
    return counts;
});
const filteredPageResults = computed(() => {
    const kw = (pageDomainFilter.value || "").trim().toLowerCase();
    return results.value.filter((r) => {
        if (!globalFilter.value && pageStatusFilter.value !== "all" && r.status !== pageStatusFilter.value) return false;
        if (kw && !r.domain.toLowerCase().includes(kw)) return false;
        return true;
    });
});
const taskOptions = computed(() =>
    tasks.value.map((t) => ({
        label: `${t.name || formatDateTime(t.createdAt)} · ${stateLabels[t.state] || t.state} · ${t.completed}/${t.total} · ${modeLabels[t.mode] || t.mode} · ${t.id.slice(0,8)}`,
        value: t.id
    }))
);
const historyLabel = computed(() => taskOptions.value.find(o => o.value === selectedID.value)?.label ||
    (task.value ? `${task.value.name || formatDateTime(task.value.createdAt)} · ${task.value.id.slice(0, 8)}` : ""));
const columns = [
    { name: "domain", label: "域名", field: "domain", align: "left" },
    { name: "status", label: "结果", field: "status", align: "left" },
    { name: "lookupType", label: "协议", field: "lookupType", align: "left" },
    { name: "expiryDate", label: "到期日", field: "expiryDate", align: "left" },
    { name: "domainStatus", label: "生命周期", field: "domainStatus", align: "left" },
    { name: "queryError", label: "说明", field: "queryError", align: "left" }
];
function showError(e, target = error) {
    let body = e.response?.data;
    if (typeof body === "string") {
        try { body = JSON.parse(body); } catch { body = null; }
    }
    const mapped = {
        task_inconsistent:"结果与输入或计数不一致，已停止导出，请核对备份。",
        retry_mismatch:"这份重查未完整对应原任务的异常项，请核对来源和任务状态。",
        control_unconfirmed:"未能确认操作结果，请刷新任务核对。"
    };
    target.value = mapped[body?.error?.code] || body?.error?.message || (!e.isAxiosError && e.message) || "读取失败，请刷新核对任务。";
}
function changeResultPage(forward) {
    if (forward) resultOffsets.value.push(nextResultOffset.value);
    else resultOffsets.value.pop();
    resultOffset.value = resultOffsets.value[resultOffsets.value.length - 1];
    results.value = [];
    nextResultOffset.value = -1;
    loadResults();
}
function changeHistoryPage(offset) {
    historyOffset.value = offset;
    tasks.value = [];
    refresh(true);
}
function setStatus(status) {
    pageStatusFilter.value = status;
    if (!globalFilter.value) return;
    resultOffsets.value = [0];
    resultOffset.value = 0;
    nextResultOffset.value = -1;
    results.value = [];
    lastResultKey = "";
    loadResults();
}
function resultKey() {
    return [selectedID.value, resultOffset.value, statusParam.value, task.value?.state, task.value?.completed].join("/");
}
async function loadResults() {
    if (!selectedID.value) return;
    const id = selectedID.value, request = ++resultRequest, status = statusParam.value, key = resultKey();
    let offset = resultOffset.value;
    const valid = () => !stopped && selectedID.value === id && request === resultRequest && statusParam.value === status;
    loadingResults.value = results.value.length === 0;
    try {
        const rows = [];
        // Keep sparse filters responsive. After eight source pages the user can continue explicitly.
        for (let part = 0; part < 8; part++) {
            const params = {offset, limit: 100 - rows.length, includeRaw: false};
            if (status) params.status = status;
            const {data} = await api.get(`/v1/tasks/${id}/results`, {params, timeout: 30000});
            if (!valid()) return false;
            if (status && data.statuses?.join(",") !== status) throw new Error("服务器未确认筛选条件");
            rows.push(...data.items);
            if (!Number.isInteger(data.nextOffset) || (data.nextOffset !== -1 && data.nextOffset <= offset)) throw new Error("结果分页位置异常");
            offset = data.nextOffset;
            if (!status || offset === -1 || rows.length >= 100 || !data.matchedTotal) break;
        }
        results.value = rows;
        nextResultOffset.value = offset;
        lastResultKey = key;
        refreshError.value = "";
        return true;
    } catch (e) {
        if (valid()) {
            lastResultKey = "";
            showError(e, refreshError);
        }
        return false;
    } finally {
        if (request === resultRequest) loadingResults.value = false;
    }
}
async function loadSelected() {
    ++resultRequest;
    transfer.value?.abort();
    details.value = null;
    samples = [];
    speedText.value = "";
    lastResultKey = "";
    resultOffset.value = 0;
    resultOffsets.value = [0];
    nextResultOffset.value = -1;
    results.value = [];
    task.value = null;
    pageStatusFilter.value = "all";
    pageDomainFilter.value = "";
    if (selectedID.value) {
        localStorage.setItem("powerwhois-task", selectedID.value);
        if (linkedID() !== selectedID.value) router.push({query:{task:selectedID.value}});
    } else if (linkedID()) router.replace({query:{}});
    await refresh(true);
}
function recordSpeed(t) {
    speedText.value = "";
    if (t.state !== "running") {
        samples = [];
        return;
    }
    const now = Date.now();
    samples = samples.filter(p => now - p.time <= 30000 && p.id === t.id && t.completed >= p.done);
    samples.push({time:now,done:t.completed,id:t.id});
    const elapsed = (now - samples[0].time) / 1000;
    const delta = t.completed - samples[0].done;
    if (elapsed < 4 || delta === 0) return;
    const rate = delta / elapsed;
    speedText.value = `最近每秒 ${rate.toFixed(1)} 条 · 约剩 ${Math.max(1,Math.ceil((t.total-t.completed)/rate/60))} 分钟`;
}
async function refresh(force = false) {
    if ((refreshing.value && !force) || stopped) return;
    const request = ++refreshRequest;
    refreshing.value = true;
    try {
        const { data, headers } = await api.get("/v1/tasks", { params: { offset: historyOffset.value, limit: 100 } });
        if (request !== refreshRequest || stopped) return;
        features.value = (headers?.["x-task-features"] || "").split(",");
        tasks.value = data.items;
        historyNext.value = data.nextOffset ?? -1;
        missingIDs.value = (data.warnings || []).map(w => w.id);
        if (!selectedID.value && tasks.value.length) {
            selectedID.value = tasks.value[0].id;
            localStorage.setItem("powerwhois-task", selectedID.value);
        }
        if (firstLoad && !formTouched.value) createOpen.value = !selectedID.value;
        firstLoad = false;
        if (selectedID.value) {
            const id = selectedID.value;
            if (!/^[\w-]+$/.test(id)) throw new Error("任务链接无效，请从历史中选择任务");
            const current = tasks.value.find(t => t.id === id && t.state) || (await api.get(`/v1/tasks/${id}`)).data;
            if (request !== refreshRequest || stopped || selectedID.value !== id) return;
            task.value = current;
            recordSpeed(current);
            const stable = ["completed","canceled"].includes(current.state) && lastResultKey === resultKey();
            if ((force || !stable) && !(await loadResults())) return;
        }
        if (request === refreshRequest) refreshError.value = "";
    } catch (e) {
        if (request !== refreshRequest || stopped) return;
        if (e.response?.status === 404) {
            task.value = null;
            results.value = [];
            if (!linkedID()) {
                selectedID.value = null;
                localStorage.removeItem("powerwhois-task");
                createOpen.value = !tasks.value.length;
            }
            refreshError.value = "找不到此任务，请从历史中选择其他任务。";
        } else showError(e, refreshError);
    } finally {
        if (request === refreshRequest) refreshing.value = false;
    }
}
async function createTask() {
    if (!file.value || creating.value) return;
    if (file.value.size > 50 * 1024 * 1024) {
        error.value = "文件超过 50 MB，请拆分后上传。";
        return;
    }
    creating.value = true;
    error.value = "";
    // Blank lines are not submitted; keep each domain's file line so server errors point at the right line.
    const fileLines = [];
    try {
        const domains = [];
        (await file.value.text())
            .replace(/^\uFEFF/, "")
            .split(/\r?\n/)
            .forEach((line, index) => {
                const value = line.trim();
                if (!value) return;
                domains.push(value);
                fileLines.push(index + 1);
            });
        const body = {
            domains,
            mode: mode.value,
            concurrency: concurrency.value === "" || concurrency.value == null ? undefined : concurrency.value,
            timeout: timeout.value,
            ...(taskName.value.trim() && {name:taskName.value.trim()}),
            ...(evidence.value !== "all" && {evidence:evidence.value}),
            retries: retries.value
        };
        const serialized = JSON.stringify(body);
        if (serialized !== submissionBody) {
            submissionKey = crypto.randomUUID();
            submissionBody = serialized;
        }
        const { data } = await api.post("/v1/tasks", body, { headers: { "Idempotency-Key": submissionKey }, timeout: 60000 });
        const n = domains.length, m = data?.total;
        if (Number.isInteger(m) && m > 0 && m < n) {
            $q.notify({ type: "info", message: `提交 ${n} 条非空记录，按主域合并 ${n - m} 条，本次任务共 ${m} 个域名` });
        }
        selectedID.value = data.id;
        file.value = null;
        taskName.value = "";
        createOpen.value = false;
        historyOffset.value = 0;
        submissionKey = null;
        submissionBody = null;
        await loadSelected();
    } catch (e) {
        showError(e);
        error.value = describeUploadError(error.value, fileLines);
        if (error.value.includes("invalid concurrency")) {
            error.value = "并发数超过服务器当前限制，请调整后重新提交。";
            const { data } = await api.get("/web/setting").catch(() => ({}));
            if (data) settings.setSetting(data);
        }
    } finally {
        creating.value = false;
    }
}
function describeUploadError(message, fileLines) {
    const match = /invalid domain at line (\d+)(?::\s*(".*"))?/.exec(message || "");
    if (!match) return message;
    const item = Number(match[1]);
    let value = match[2] || "";
    try {
        value = value ? JSON.parse(value) : "";
    } catch {
        value = value.slice(1, -1);
    }
    return `文件第 ${fileLines[item - 1] || item} 行不是有效的纯域名${value ? `：“${value}”` : ""}。整批未创建，请修正或删除该行后重新上传。`;
}
async function control(action, id = selectedID.value) {
    if (acting.value || stopped || id !== selectedID.value) return;
    acting.value = true;
    try {
        const config = {};
        if (action === "retry") {
            config.timeout = 60000;
            if (hasFeature("retry-idempotency")) {
                if (!retryKeys.has(id)) retryKeys.set(id,crypto.randomUUID());
                config.headers = { "Idempotency-Key":retryKeys.get(id) };
            }
        }
        const { data } = await api.post(`/v1/tasks/${id}/${action}`,null,config);
        if (action === "retry") retryKeys.delete(id);
        if (selectedID.value !== id || stopped) return;
        task.value = data;
        if (action === "retry") {
            selectedID.value = data.id;
            historyOffset.value = 0;
            await loadSelected();
        } else await refresh(true);
    } catch (e) {
        if (action === "retry" && (!e.response || e.response.status >= 500)) {
            error.value = "未收到重查结果，可能已创建。请在历史中核对来源任务，勿直接重复提交。";
            await refresh(true);
        } else showError(e);
    } finally {
        acting.value = false;
    }
}
function confirmCancel() {
    const id = selectedID.value;
    $q.dialog({ title: "取消这个任务？", message: "已完成的结果会完整保留。取消后不可继续，但可随时导出已有结果。", cancel: "保留任务", ok: "确认取消" }).onOk(
        () => control("cancel", id)
    );
}
async function copyID() {
    try {
        await copyToClipboard(task.value.id);
        $q.notify({ message: "任务 ID 已复制", type: "positive" });
    } catch {
        error.value = "复制失败，请手动复制任务 ID。";
    }
}
async function copyDetailRaw() {
    if (!details.value?.rawResponse) return;
    try {
        await copyToClipboard(details.value.rawResponse);
        $q.notify({ message: "原始响应已复制", type: "positive" });
    } catch {
        $q.notify({ message: "复制失败，请手动选择复制", type: "warning" });
    }
}
async function openDetails(row) {
    const id = selectedID.value;
    const request = ++detailRequest;
    const isCurrent = () => request === detailRequest && !stopped && selectedID.value === id && details.value != null;
    details.value = row;
    detailError.value = "";
    loadingDetail.value = true;
    try {
        const { data } = await api.get(`/v1/tasks/${id}/results/${row.order}`);
        if (isCurrent()) details.value = data;
    } catch (e) {
        if (isCurrent()) detailError.value = e.response?.data?.error?.message || "读取原始响应失败，请重试。";
    } finally {
        if (isCurrent()) loadingDetail.value = false;
    }
}
function onVisibilityChange() {
    if (!document.hidden) refresh(true);
}
async function copyLink() {
    try {
        const url = new URL(location.href);
        url.searchParams.set("task", task.value.id);
        await copyToClipboard(url.href);
        $q.notify({ message: "任务链接已复制", type:"positive" });
    } catch {
        error.value = "复制失败，请使用任务 ID。";
    }
}
function selectParent() {
    selectedID.value = task.value.parentTaskId;
    loadSelected();
}
async function reviewCandidates() {
    if (reviewing.value || exporting.value || web.busy) {
        error.value = "请先等待当前操作完成。";
        return;
    }
    const id = task.value.id, total = task.value.counts.not_found, max = settings.webCheckDomainLimit;
    const draft = web.webDomainInput;
    const ask = (title, message, ok, cancel = "取消") => new Promise(resolve =>
        $q.dialog({title,message,ok,cancel}).onOk(() => resolve(true)).onDismiss(() => resolve(false)));
    const controller = new AbortController();
    transfer.value = controller;
    reviewing.value = true;
    error.value = "";
    try {
        if (total > max && !await ask("候选超过网页上限", `共 ${total} 条，最多可复核 ${max} 条。需要全部记录时请选择未找到并导出。`, `取前 ${max} 条`)) return;
        const target = Math.min(total,max);
        const domains = new Set();
        for (let offset = 0; offset >= 0 && domains.size < target;) {
            const {data} = await api.get(`/v1/tasks/${id}/results`, {signal:controller.signal, timeout:30000,
                params:{offset,limit:Math.min(target-domains.size,1000),status:"not_found",includeRaw:false}});
            if (data.statuses?.join(",") !== "not_found" || data.matchedTotal !== total ||
                !Number.isInteger(data.nextOffset) || (data.nextOffset !== -1 && data.nextOffset <= offset)) throw new Error("候选清单已变化，请刷新后重新复核。");
            for (const row of data.items) {
                if (row.status !== "not_found" || !row.domain) throw new Error("候选状态不一致，请重新查询。");
                domains.add(row.domain);
            }
            offset = data.nextOffset;
            scanText.value = `已读取候选 ${domains.size} / ${target}`;
        }
        if (domains.size !== target) throw new Error("候选数量不完整，请刷新后重试。");
        let names = [...domains];
        if (draft.trim()) {
            const choice = await new Promise(resolve => $q.dialog({
                title:"网页查询已有输入", message:`从任务 ${id.slice(0,8)} 带入 ${target} 个域名，原有输入如何处理？`,
                options:{type:"radio",model:"merge",items:[{label:"合并并去重",value:"merge"},{label:"替换原输入",value:"replace"}]},
                cancel:"取消",ok:"带入网页"
            }).onOk(resolve).onDismiss(() => resolve(null)));
            if (!choice) return;
            if (choice === "merge") names = [...new Set([...draft.split(/\r?\n/).map(s => s.trim().toLowerCase()).filter(Boolean),...names])];
        }
        if (names.length > settings.webCheckDomainLimit) throw new Error("合并后超过网页上限，请精简原有输入或改为替换。");
        controller.signal.throwIfAborted();
        if (id !== selectedID.value || web.webDomainInput !== draft || web.busy || stopped) return;
        emit("review",names);
    } catch (e) {
        if (!controller.signal.aborted) showError(e);
    } finally {
        transfer.value = null;
        reviewing.value = false;
        scanText.value = "";
    }
}
async function exportResults(status = "", merge = false) {
    if (exporting.value || reviewing.value) return;
    const controller = new AbortController();
    transfer.value = controller;
    exporting.value = true;
    error.value = "";
    try {
        const output = await readExport(api, task.value, {status,merge,includeRegistrar: includeRegistrar.value,signal:controller.signal,
            progress: count => { scanText.value = `已读取 ${count} 条`; }});
        controller.signal.throwIfAborted();
        const url = URL.createObjectURL(new Blob(output.chunks, { type: "text/csv;charset=utf-8" }));
        const link = document.createElement("a");
        link.href = url;
        link.download = output.filename;
        link.click();
        setTimeout(() => URL.revokeObjectURL(url), 1000);
        if (merge) $q.notify({message:`已合并 ${output.count} 条，仍有 ${output.errors} 条异常`,type:"positive"});
        if (!output.complete) $q.notify({message:"本次仅导出已读取的结果，未核验完整性。任务完成后可重新导出。", type:"warning"});
    } catch (e) {
        if (!controller.signal.aborted) showError(e);
    } finally {
        transfer.value = null;
        scanText.value = "";
        exporting.value = false;
    }
}

watch(linkedID, (id) => {
    if (id && id !== selectedID.value) {
        selectedID.value = id;
        loadSelected();
    }
});
// Poll every 2 s while a listed task can still change; otherwise every 15 s to pick up CLI/API/MCP tasks.
const isActive = (t) => t?.state === "queued" || t?.state === "running";
let lastPoll = 0;
onMounted(() => {
    refresh();
    timer = setInterval(() => {
        if (document.hidden || loadingResults.value) return;
        if (!isActive(task.value) && !tasks.value.some(isActive) && Date.now() - lastPoll < 15000) return;
        lastPoll = Date.now();
        refresh();
    }, 2000);
    document.addEventListener("visibilitychange", onVisibilityChange);
});
onBeforeUnmount(() => {
    stopped = true;
    transfer.value?.abort();
    clearInterval(timer);
    document.removeEventListener("visibilitychange", onVisibilityChange);
});
</script>
<style scoped>
h2 {
    font-size: 20px;
    font-weight: 700;
    margin: 0;
    line-height: 1.35;
}
h3 {
    font-size: 17px;
    font-weight: 600;
    margin: 0;
}
.batch-options {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 12px;
    align-items: start;
}
.batch-history {
    display: flex;
    align-items: center;
    gap: 8px;
}
.batch-history .q-select {
    flex: 1;
    min-width: 0;
}
.task-title {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
}
.task-title code {
    font-size: 12.5px;
    background: var(--tint);
    padding: 2px 8px;
    border-radius: 4px;
    overflow-wrap: anywhere;
}
.task-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 10px;
    margin: 16px 0;
}
.result-filter-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
    margin: 14px 0;
}
.result-filter-row .status-filters { margin: 0; }
.task-facts { display: flex; flex-wrap: wrap; gap: 12px 36px; margin: 15px 0 12px; }
.task-facts dt { color: var(--muted); font-size: 12px; }
.task-facts dd { margin: 2px 0 0; color: var(--ink); font-weight: 600; font-variant-numeric: tabular-nums; }
.result-pager {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 14px 0 2px;
}
.empty-state {
    color: var(--muted);
    padding: 28px 4px;
    margin: 0;
    line-height: 1.7;
}
.result-detail {
    width: 800px;
    max-width: 94vw;
}
@media (max-width: 600px) {
    .batch-options {
        grid-template-columns: 1fr 1fr;
    }
    .batch-create { margin-bottom: 12px; }
    .batch-history-card { padding: 12px; }
    .task-facts { gap: 8px 20px; margin-block: 10px; }
    .task-title strong { max-width: 100%; overflow-wrap: anywhere; }
    .result-pager { font-size: 13px; gap: 4px; }
    .result-pager :deep(.q-icon) { margin: 0; }
    .result-filter-row { margin-block: 10px; }
    .result-filter-row .status-filters { display: grid; grid-template-columns: repeat(3, 1fr); width: 100%; }
    .status-filters button { padding-inline: 4px; }
}
</style>
