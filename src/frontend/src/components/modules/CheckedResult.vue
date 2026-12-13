<template>
    <q-card flat class="workspace-card result-card" v-if="domainResults.length > 0">
        <div class="result-title">
            <h2>查询结果</h2>
            <span>实际查询 {{ domainResults.length }} 个主域<template v-if="resultType === 'webCheck' && webStore.submittedCount > domainResults.length">，已合并 {{ webStore.submittedCount - domainResults.length }} 项</template></span>
        </div>
        <q-table ref="table"
            :rows="filteredResults"
            row-key="domainID"
            :columns="tableColumns"
            :visibleColumns="$q.screen.width < 900 ? visibleColumns.filter(c => ['domain', 'status', 'registerStatus'].includes(c)) : visibleColumns"
            v-model:pagination="tablePagination"
            :selection="canRegister ? 'multiple' : 'none'"
            :selected="selectedDomains"
            @update:selected="selectedDomains = $event.filter(row => !blocked(row))"
            :rows-per-page-options="[25, 50, 100]"
            flat
            aria-label="域名查询结果"
            no-data-label="没有匹配的域名，可更换状态或清空搜索。"
            class="bg-white"
        >
            <template v-slot:top>
                <div class="full-width">
                    <div class="row items-center q-gutter-sm">
                        <q-input dense outlined v-model="filter" aria-label="搜索结果域名" placeholder="搜索域名…" clearable class="result-search">
                            <template #prepend><q-icon name="filter_list" size="18px" /></template>
                        </q-input>
                        <q-btn
                            outline
                            no-caps
                            size="13px"
                            color="primary"
                            icon="refresh"
                            :label="`重查本轮异常（${retryableCount}）`"
                            @click="requerycheckedErrorDomains()"
                            v-if="retryableCount > 0"
                            :disable="webStore.busy"
                            :loading="webStore.pendingQuery === 'retry'"
                        />
                        <q-btn
                            unelevated
                            no-caps
                            size="13px"
                            color="positive"
                            icon="shopping_cart_checkout"
                            :label="`注册选中 (${selectedDomains.length})`"
                            :disable="webStore.busy"
                            @click="registerSelectedDomains()"
                            v-if="canRegister && selectedDomains.length > 0 && webStore.unCheckDomains < 1"
                        />

                        <q-space />

                        <q-btn
                            flat
                            dense
                            no-caps
                            size="13px"
                            color="primary"
                            icon="content_copy"
                            :label="`复制筛选域名（${filteredResults.length}）`"
                            :disable="filteredResults.length === 0"
                            @click="copyFilteredDomains"
                        >
                            <q-tooltip>复制当前筛选条件下的全部域名</q-tooltip>
                        </q-btn>
                        <q-btn
                            outline
                            dense
                            no-caps
                            size="13px"
                            color="primary"
                            icon="download"
                            :label="`导出筛选结果（${filteredResults.length}）`"
                            :disable="filteredResults.length === 0"
                            class="q-px-sm"
                            @click="exportFilteredCsv"
                        >
                            <q-tooltip>导出当前筛选结果为 CSV 文件</q-tooltip>
                        </q-btn>
                    </div>

                    <q-checkbox v-if="hasRegistrar" v-model="includeRegistrar" label="CSV 附加注册商" dense class="q-mt-sm" />
                    <div class="status-filters" role="group" aria-label="筛选查询状态">
                        <button v-for="item in filters" :key="item.key" type="button" :aria-pressed="statusFilter === item.key"
                            @click="toggleStatusFilter(item.key)">
                            {{ item.label }} <span>{{ item.count }}</span>
                        </button>
                        <q-btn v-if="filter || statusFilter !== 'all'" flat dense color="primary" label="清除筛选" @click="clearFilters" />
                        <span v-if="summaryCounts.pending" class="pending-count">待完成 {{ summaryCounts.pending }}</span>
                    </div>
                    <div v-if="canRegister" class="mode-description">
                        全选本页候选 {{ pageCandidates.length }} 个。未找到不保证可注册，请以注册商结果为准。
                        <template v-if="selectedDomains.length">
                            已选 {{ selectedDomains.length }} 个，其中其他页 {{ otherPageCount }} 个。
                            <q-btn flat dense label="清空选择" @click="selectedDomains = []" />
                        </template>
                    </div>
                </div>
            </template>

            <template #header-selection>
                <q-checkbox :model-value="pageSelected" :disable="!pageCandidates.length || webStore.busy"
                    :aria-label="`全选本页候选 ${pageCandidates.length} 个`" @update:model-value="togglePage">
                    <q-tooltip>全选本页候选 {{ pageCandidates.length }} 个</q-tooltip>
                </q-checkbox>
            </template>

            <template #body-selection="scope">
                <span :title="blocked(scope.row, true) || '注册候选'">
                    <q-checkbox v-model="scope.selected" :disable="!!blocked(scope.row) || webStore.busy"
                        :aria-label="`${scope.row.domain}，${blocked(scope.row, true) || '注册候选'}`" />
                </span>
            </template>

            <template v-slot:body-cell-domain="props">
                <q-td :props="props">
                    <div class="row items-center q-gutter-xs">
                        <q-btn
                            v-if="props.row.isChecked"
                            flat
                            dense
                            no-caps
                            color="primary"
                            class="domain-mono q-px-xs"
                            :label="props.row.domain"
                            @click="showCheckedRawResponse(props.row)"
                        />
                        <span v-else class="domain-mono">{{ props.row.domain }}</span>
                        <q-badge v-if="props.row.isChecked && props.row.viaProxy" outline color="indigo-7" class="q-px-xs">代理</q-badge>
                    </div>
                </q-td>
            </template>

            <template v-slot:body-cell-typoType="props">
                <q-td :props="props">
                    <span>{{ formatTypoTypes(props.row) }}</span>
                </q-td>
            </template>

            <template v-slot:body-cell-status="props">
                <q-td :props="props">
                    <div>
                        <q-btn
                            v-if="props.row.isChecked"
                            flat
                            dense
                            no-caps
                            :icon-right="$q.screen.width < 900 ? undefined : 'description'"
                            size="13px"
                            :label="statusLabels[props.row.status] || props.row.status"
                            :color="statusColors[props.row.status] || 'grey-8'"
                            :aria-label="`${props.row.domain}：${statusLabels[props.row.status]}，查看原始响应`"
                            @click="showCheckedRawResponse(props.row)"
                        >
                            <q-tooltip>{{ props.row.errorInfo || props.row.errorCode ? formatQueryError(props.row.errorInfo, props.row.errorCode) : "点击查看来源与原始响应" }}</q-tooltip>
                        </q-btn>
                        <span v-else><q-spinner-ios color="primary" size="1.6em" /></span>
                    </div>
                </q-td>
            </template>

            <template v-slot:body-cell-createdDate="props">
                <q-td :props="props">
                    <span v-if="props.row.isChecked">{{ props.row.createdDate || "—" }}</span>
                </q-td>
            </template>

            <template v-slot:body-cell-expiryDate="props">
                <q-td :props="props">
                    <span v-if="props.row.isChecked">{{ props.row.expiryDate || "—" }}</span>
                </q-td>
            </template>

            <template v-slot:body-cell-nameServer="props">
                <q-td :props="props">
                    <div v-if="props.row.isChecked">
                        <div v-for="(dnsItem, index) in props.row.nameServer" :key="index">
                            {{ dnsItem }}
                        </div>
                    </div>
                </q-td>
            </template>

            <template v-slot:body-cell-domainStatus="props">
                <q-td :props="props">
                    <span v-if="props.row.isChecked" :title="props.row.rawDomainStatus?.join(', ')">{{ formatLifecycle(props.row) }}</span>
                </q-td>
            </template>

            <template v-slot:body-cell-registerStatus="props">
                <q-td :props="props">
                    <div>
                        <q-btn
                            v-if="props.row.selectedRegister && props.row.registerStatus"
                            flat
                            dense
                            no-caps
                            size="13px"
                            :icon-right="$q.screen.width < 900 ? undefined : 'receipt_long'"
                            :label="registrationLabels[props.row.registerStatus] || props.row.registerStatus"
                            :color="props.row.registerStatus === 'success' ? 'positive' : props.row.registerStatus === 'outcome_unknown' ? 'warning' : 'negative'"
                            :aria-label="`${props.row.domain}，${registrationLabels[props.row.registerStatus]}，查看注册详情`"
                            @click="showRegisterRawResponse(props.row)"
                        />
                        <span v-else-if="props.row.selectedRegister"><q-spinner-ios color="primary" size="1.6em" /></span>
                    </div>
                </q-td>
            </template>
        </q-table>
    </q-card>

    <q-dialog :model-value="!!confirmation" @update:model-value="confirmation = null">
        <q-card v-if="confirmation" class="preview-card">
            <q-card-section>
                <h2 class="text-h6 q-ma-none">确认注册 {{ confirmation.entries.length }} 个域名？</h2>
                <p>注册接口为 {{ confirmation.provider }}。提交可能扣费且无法撤回。断线后请先向注册商核实订单。</p>
                <pre class="raw-response-box">{{ confirmation.entries.map(entry => entry.domain).join("\n") }}</pre>
            </q-card-section>
            <q-card-actions align="right">
                <q-btn flat label="取消" autofocus @click="confirmation = null" />
                <q-btn unelevated color="primary" label="确认提交注册" @click="confirmRegistration" />
            </q-card-actions>
        </q-card>
    </q-dialog>

    <q-dialog v-model="showCheckedRawResponseDialog">
        <q-card class="result-detail" style="width: 760px; max-width: 94vw; max-height: 90vh">
            <q-card-section class="row items-center q-py-sm">
                <div class="text-subtitle1 text-weight-bold domain-mono">{{ checkedDetailRow?.domain }}</div>
                <q-badge v-if="checkedDetailRow?.status" :color="statusColors[checkedDetailRow.status] || 'grey-8'" class="q-ml-sm">
                    {{ statusLabels[checkedDetailRow.status] || checkedDetailRow.status }}
                </q-badge>
                <q-badge v-if="checkedDetailRow?.viaProxy" outline color="indigo-7" class="q-ml-xs">经由 SOCKS5 代理</q-badge>
                <q-space />
                <q-btn
                    flat
                    dense
                    no-caps
                    icon="content_copy"
                    label="复制原文"
                    color="primary"
                    class="q-mr-xs"
                    :disable="!checkedDetailRow?.rawResponse"
                    @click="copyText(checkedDetailRow.rawResponse, '原始响应已复制')"
                />
                <q-btn icon="close" aria-label="关闭详情" flat round dense v-close-popup />
            </q-card-section>

            <q-separator />

            <q-card-section>
                <div v-if="checkedDetailRow" class="detail-meta text-body2 q-mb-sm">
                    <div v-if="formatTypoTypes(checkedDetailRow)"><strong>变体规则：</strong>{{ formatTypoTypes(checkedDetailRow) }}</div>
                    <div v-if="checkedDetailRow.source || checkedDetailRow.lookupType">
                        <strong>查询来源：</strong>{{ checkedDetailRow.source || "—" }}（{{ checkedDetailRow.lookupType || "—" }}）
                    </div>
                    <div v-if="checkedDetailRow.queriedAt">
                        <strong>查询时间：</strong>{{ formatDateTime(checkedDetailRow.queriedAt) }}
                    </div>
                    <div v-if="checkedDetailRow.createdDate || checkedDetailRow.expiryDate">
                        <strong>创建 / 到期：</strong>{{ checkedDetailRow.createdDate || "—" }} → {{ checkedDetailRow.expiryDate || "—" }}
                    </div>
                    <div v-if="checkedDetailRow.registrar"><strong>当前注册商：</strong>{{ checkedDetailRow.registrar }}</div>
                    <div v-if="checkedDetailRow.status === 'Taken'">
                        <strong>生命周期：</strong>{{ formatLifecycle(checkedDetailRow) }}
                        <span v-if="checkedDetailRow.rawDomainStatus?.length">（{{ checkedDetailRow.rawDomainStatus.join(", ") }}）</span>
                    </div>
                    <div v-if="checkedDetailRow.nameServer?.length && checkedDetailRow.nameServer[0] !== 'N/A'">
                        <strong>权威 DNS：</strong>{{ checkedDetailRow.nameServer.join(", ") }}
                    </div>
                </div>
                <q-banner v-if="checkedDetailRow?.errorInfo || checkedDetailRow?.errorCode" dense class="bg-orange-1 text-deep-orange-10 q-mb-sm rounded-borders">
                    <div>{{ formatQueryError(checkedDetailRow.errorInfo, checkedDetailRow.errorCode) }}</div>
                    <div v-if="checkedDetailRow.errorInfo && formatQueryError(checkedDetailRow.errorInfo, checkedDetailRow.errorCode) !== checkedDetailRow.errorInfo" class="text-caption text-grey-8 q-mt-xs">
                        原始信息：{{ checkedDetailRow.errorInfo }}
                    </div>
                </q-banner>
                <RawResponse :raw="checkedDetailRow?.rawResponse" />
            </q-card-section>
        </q-card>
    </q-dialog>

    <q-dialog v-model="showRegisterRawResponseDialog">
        <q-card class="result-detail" style="width: 760px; max-width: 94vw; max-height: 90vh">
            <q-card-section class="row items-center q-py-sm">
                <div class="text-subtitle1 text-weight-bold">{{ registerDetail?.domain }} · 注册响应详情</div>
                <q-space />
                <q-btn
                    flat
                    dense
                    no-caps
                    icon="content_copy"
                    label="复制内容"
                    color="primary"
                    class="q-mr-xs"
                    :disable="!registerDetail?.registerRawResponse"
                    @click="copyText(registerDetail?.registerRawResponse, '注册响应已复制')"
                />
                <q-btn icon="close" aria-label="关闭详情" flat round dense v-close-popup />
            </q-card-section>

            <q-separator />

            <q-card-section>
                <q-banner v-if="registerDetail?.registerStatus === 'outcome_unknown'" dense class="bg-orange-1 text-deep-orange-10 q-mb-sm">
                    订单状态待核实，请先核对注册商订单，勿重复提交。
                </q-banner>
                <q-banner v-else-if="registerDetail?.registerStatus === 'failed'" dense class="bg-orange-1 text-deep-orange-10 q-mb-sm">
                    注册失败。请先核对注册商订单，确认未扣费后才手动重试。
                </q-banner>
                <div v-if="registerDetail?.auditId" class="detail-meta q-mb-sm">
                    <div><strong>本系统审计号：</strong>{{ registerDetail.auditId }}</div>
                    <q-btn flat dense no-caps color="primary" label="复制审计号" icon="content_copy" @click="copyText(registerDetail.auditId, '审计号已复制')" />
                </div>
                <RawResponse :raw="registerDetail?.registerRawResponse" />
            </q-card-section>
        </q-card>
    </q-dialog>
</template>

<script setup>
import { ref, computed, onMounted, watch } from "vue";
import { useQuasar, copyToClipboard, date } from "quasar";
import { status, send, submitQuery } from "src/utils/websocketHandler";
import { useTokenStore } from "src/stores/tokenStore";
import { useWebStore } from "src/stores/webStore";
import { useSettingStore } from "src/stores/settingStore";
import { typoTypes, typoTypeCcTld } from "src/utils/globalDefinition";
import { buildWebResultsCsv, downloadCsvContent } from "src/utils/exportCsv";
import { registrationBlock } from "src/utils/registration";
import RawResponse from "./RawResponse.vue";
import { formatLifecycle, formatQueryError, formatDateTime } from "src/utils/formatError";

defineOptions({
    name: "CheckedResult"
});

const props = defineProps({
    domainResults: {
        type: Array,
        default: () => []
    },
    resultType: {
        type: String,
        required: true
    },
    queryType: {
        type: String,
        required: true
    },
    registerType: {
        type: String,
        default: null
    }
});

const $q = useQuasar();

const tokenStore = useTokenStore();
const webStore = useWebStore();
const settingStore = useSettingStore();

const canRegister = computed(() => !!tokenStore.token && settingStore.registerApis.length > 0);
const table = ref(null);
const confirmation = ref(null);
const selectedDomains = ref([]);
const includeRegistrar = ref(false);
const hasRegistrar = computed(() => props.domainResults.some((row) => row.registrar));
const pageRows = computed(() => table.value?.computedRows || []);
const pageCandidates = computed(() => pageRows.value.filter((row) => !blocked(row, true)));
const selectedIds = computed(() => new Set(selectedDomains.value.map((row) => row.domainID)));
const otherPageCount = computed(() => selectedDomains.value.length - pageRows.value.filter((row) => selectedIds.value.has(row.domainID)).length);
const pageSelected = computed(() => {
    const count = pageCandidates.value.filter((row) => selectedIds.value.has(row.domainID)).length;
    return !count ? false : count === pageCandidates.value.length ? true : null;
});

function blocked(row, bulk = false) {
    const other = webStore.byTab[row.checkType === "webCheck" ? "typoCheck" : "webCheck"].get(row.domain);
    if (other?.selectedRegister && (bulk || other.registerStatus !== "failed")) return "另一页已提交，请先核对订单";
    return registrationBlock(row, bulk);
}

function togglePage() {
    const pageIDs = new Set(pageCandidates.value.map((row) => row.domainID));
    const kept = selectedDomains.value.filter((row) => !pageIDs.has(row.domainID));
    selectedDomains.value = pageSelected.value ? kept : kept.concat(pageCandidates.value);
}
const registrationLabels = {
    success: "注册成功",
    failed: "注册失败",
    error: "注册出错",
    outcome_unknown: "待核实订单"
};

const showCheckedRawResponseDialog = ref(false);
const checkedDetailRow = ref(null);

const showRegisterRawResponseDialog = ref(false);
const registerDetail = ref(null);

const tableColumns = ref([
    { name: "domainID", label: "ID", field: "domainID", align: "center", sortable: true },
    { name: "domain", label: "域名", field: "domain", align: "left", sortable: true },
    { name: "typoType", label: "Typo 类型", field: "typoType", align: "left", sortable: true },
    { name: "status", label: "注册结论", field: "status", align: "center", sortable: true },
    { name: "lookupType", label: "协议", field: "lookupType", align: "center", sortable: true },
    { name: "createdDate", label: "创建日期", field: "createdDate", align: "left", sortable: true },
    { name: "expiryDate", label: "过期日期", field: "expiryDate", align: "left", sortable: true },
    { name: "nameServer", label: "权威 DNS", field: "nameServer", align: "left" },
    { name: "domainStatus", label: "生命周期", field: "domainStatus", align: "left", sortable: true },
    { name: "registerStatus", label: "注册结果", field: "registerStatus", align: "center", sortable: true },
    { name: "isChecked", label: "", field: "isChecked", align: "center" }
]);

const visibleColumns = ref(["domain", "status", "createdDate", "expiryDate", "nameServer", "domainStatus"]);

const filter = ref("");
const statusFilter = ref("all");
const statusLabels = { Taken: "已注册", NotFound: "未找到", Free: "未找到", Unknown: "未知", Timeout: "超时", Error: "错误" };
const statusColors = { Taken: "blue-8", NotFound: "teal-8", Free: "teal-8", Unknown: "blue-grey-7", Timeout: "deep-orange-8", Error: "negative" };

const summaryCounts = computed(() => {
    const counts = { taken: 0, free: 0, unknown: 0, timeout: 0, error: 0, pending: 0 };
    for (const row of props.domainResults) {
        if (!row.isChecked) counts.pending++;
        else if (row.status === "Taken") counts.taken++;
        else if (row.status === "NotFound" || row.status === "Free") counts.free++;
        else if (row.status === "Unknown") counts.unknown++;
        else if (row.status === "Timeout") counts.timeout++;
        else if (row.status === "Error") counts.error++;
    }
    return counts;
});

const retryableCount = computed(() => summaryCounts.value.error + summaryCounts.value.timeout + summaryCounts.value.unknown);
const filters = computed(() => [
    { key: "all", label: "全部", count: props.domainResults.length },
    ...[["Taken", "taken"], ["NotFound", "free"], ["Unknown", "unknown"], ["Timeout", "timeout"], ["Error", "error"]]
        .map(([key, count]) => ({ key, label: statusLabels[key], count: summaryCounts.value[count] }))
]);

const filteredResults = computed(() => {
    const keyword = (filter.value || "").trim().toLowerCase();
    return props.domainResults.filter((d) => {
        if (keyword && !d.domain.includes(keyword)) return false;
        if (statusFilter.value === "all") return true;
        if (statusFilter.value === "NotFound") return d.status === "NotFound" || d.status === "Free";
        return d.status === statusFilter.value;
    });
});

const tablePagination = ref({ page: 1, rowsPerPage: 25 });

function clearFilters() {
    filter.value = "";
    statusFilter.value = "all";
    tablePagination.value.page = 1;
}

watch([filter, statusFilter], () => { tablePagination.value.page = 1; });

function toggleStatusFilter(next) {
    statusFilter.value = statusFilter.value === next ? "all" : next;
}

function formatTypoTypes(row) {
    const list = Array.isArray(row.typoTypes) && row.typoTypes.length ? row.typoTypes : row.typoType ? [row.typoType] : [];
    return list.map((t) => typoTypeCcTld[t] || typoTypes[t] || t).join(" / ");
}

async function copyText(text, successMsg) {
    try {
        await copyToClipboard(text);
        $q.notify({ position: "bottom", type: "positive", message: successMsg });
    } catch {
        $q.notify({ position: "bottom", type: "warning", message: "复制失败，请手动选中复制" });
    }
}

async function copyFilteredDomains() {
    const names = filteredResults.value.map((r) => r.domain);
    if (!names.length) return;
    await copyText(names.join("\n"), `已复制 ${names.length} 个域名`);
}

function exportFilteredCsv() {
    if (!filteredResults.value.length) return;
    const csv = buildWebResultsCsv(filteredResults.value, props.resultType === "typoCheck", includeRegistrar.value);
    const stamp = date.formatDate(Date.now(), "YYYYMMDD-HHmmss");
    downloadCsvContent(csv, `powerwhois-${props.resultType}-${stamp}.csv`);
}

// Columns follow the modes that produced these rows, not the selector the user may have changed since.
const resultMode = computed(() => {
    const modes = webStore.resultModes[props.resultType] || [];
    if (modes.length === 1) return modes[0];
    return modes.length > 1 ? "mixedQuery" : props.queryType;
});

function updateVisibleColumns() {
    const mode = resultMode.value;
    if (mode == "whoisQuery" || mode == "whoisQueryWithProxy") {
        if (props.resultType == "webCheck") {
            visibleColumns.value = ["domain", "status", "createdDate", "expiryDate", "nameServer", "domainStatus"];
        } else if (props.resultType == "typoCheck") {
            visibleColumns.value = ["domain", "typoType", "status", "createdDate", "expiryDate", "nameServer", "domainStatus"];
        }
    } else if (mode == "dnsQuery") {
        if (props.resultType == "webCheck") {
            visibleColumns.value = ["domain", "status", "nameServer"];
        } else if (props.resultType == "typoCheck") {
            visibleColumns.value = ["domain", "typoType", "status", "nameServer"];
        }
    } else if (mode == "mixedQuery") {
        if (props.resultType == "webCheck") {
            visibleColumns.value = ["domain", "status", "lookupType", "createdDate", "expiryDate", "nameServer", "domainStatus"];
        } else if (props.resultType == "typoCheck") {
            visibleColumns.value = ["domain", "typoType", "status", "lookupType", "createdDate", "expiryDate", "nameServer", "domainStatus"];
        }
    } else {
        if (props.resultType == "webCheck") {
            visibleColumns.value = ["domain", "status", "lookupType"];
        } else if (props.resultType == "typoCheck") {
            visibleColumns.value = ["domain", "typoType", "status", "lookupType"];
        }
    }

    if (canRegister.value || (tokenStore.token && props.domainResults.some((row) => row.selectedRegister))) {
        visibleColumns.value.push("registerStatus");
    }
}

function isWebsocketConnected() {
    if (status.value == "OPEN") {
        return true;
    }
    $q.notify({
        position: "bottom",
        type: "warning",
        message: "网络连接已断开，请点击右上角“重连”或刷新页面后重试",
        progress: true,
        timeout: 5000,
        actions: [{ label: "确定", color: "white" }]
    });
    return false;
}

function showCheckedRawResponse(data) {
    checkedDetailRow.value = data;
    showCheckedRawResponseDialog.value = true;
}

function showRegisterRawResponse(data) {
    registerDetail.value = data;
    showRegisterRawResponseDialog.value = true;
}

function requerycheckedErrorDomains() {
    const domains = props.domainResults.filter((row) => ["Error", "Timeout", "Unknown"].includes(row.status)).map((row) => row.domain);
    // The retry uses the currently selected mode (e.g. switch to the proxy) and replaces rows of this tab only.
    if (domains.length) submitQuery("webCheck", { queryType: props.queryType, domains }, props.resultType);
}

function registerSelectedDomains() {
    if (!selectedDomains.value.length || webStore.busy || !isWebsocketConnected()) return;
    if (!props.registerType) {
        $q.notify({ type: "warning", message: "请展开「手动注册接口」并选择注册商" });
        return;
    }
    if (selectedDomains.value.some((row) => blocked(row))) {
        $q.notify({ type: "warning", message: "部分域名已不可选，请重新核对。" });
        return;
    }
    confirmation.value = {
        token: tokenStore.token,
        provider: props.registerType,
        entries: selectedDomains.value.map(({ domainID, domain }) => ({ domainID, domain }))
    };
}

function confirmRegistration() {
    const intent = confirmation.value;
    if (!intent) return;
    confirmation.value = null;
    const selected = new Set(selectedDomains.value.map((row) => row.domainID));
    const current = new Map(props.domainResults.map((row) => [row.domainID, row]));
    const rows = intent.entries.map(({ domainID }) => current.get(domainID));
    const names = new Set(intent.entries.map((entry) => entry.domain));
    if (!intent.token || tokenStore.token !== intent.token || webStore.busy || !isWebsocketConnected() ||
        props.registerType !== intent.provider || !settingStore.registerApis.includes(intent.provider) ||
        names.size !== rows.length || selected.size !== rows.length ||
        rows.some((row, i) => !row || !selected.has(row.domainID) || row.domain !== intent.entries[i].domain || blocked(row))) {
        $q.notify({ type: "warning", message: "会话、选择或结果已变更，请重新核对。" });
        return;
    }
    const data = { registerType: intent.provider, confirmed: true, domains: [...names] };
    if (send(JSON.stringify({ event: "register", data }), false)) {
        webStore.setRegisteringDomains(rows);
        selectedDomains.value = [];
    } else {
        $q.notify({ type: "warning", message: "连接已中断，注册请求未发送。" });
    }
}

onMounted(() => {
    updateVisibleColumns();
});

watch(() => [resultMode.value, props.resultType, canRegister.value], updateVisibleColumns);
watch(status, (connection) => {
    if (connection === "OPEN" || !confirmation.value) return;
    confirmation.value = null;
    $q.notify({ type: "warning", message: "连接已中断，请重连后重新核对注册清单。" });
});
watch(
    () => props.domainResults[0]?.domainID,
    () => {
        clearFilters();
        includeRegistrar.value = false;
        selectedDomains.value = [];
    }
);
</script>
