import { defineStore } from "pinia";
import { date } from "quasar";

export const useWebStore = defineStore("web", {
    state: () => ({
        domains: [],
        queryTab: "webCheck",
        submittedCount: 0,
        pendingInputCount: 0,
        typoRules: ["www", "skipLetter", "wrongHorizontalKey"],
        typoSuffixes: null,
        typoAdded: [],
        restoredDraft: false,
        unCheckDomains: 0,
        unRegisterDomains: 0,
        checkedTakenDomains: 0,
        checkedFreeDomains: 0,
        checkedUnknownDomains: 0,
        checkedTimeoutDomains: 0,
        checkedErrorDomains: 0,
        pendingQuery: null,
        // Tab whose rows a pending retry replaces; both tabs send retries as webCheck events.
        pendingScope: null,
        pendingMode: null,
        // Query modes behind each tab's current rows, so result columns do not follow the live selector.
        resultModes: { webCheck: [], typoCheck: [] },
        // Preserve draft inputs and mode selections across tab switches.
        webDomainInput: "",
        webQueryType: "whoisQuery",
        typoDomainInput: "",
        typoQueryType: "whoisQuery",
        // Row IDs stay unique across tabs because registration selects rows by ID.
        nextDomainID: 1
    }),

    getters: {
        // This index depends only on membership, so updating a result never rebuilds it.
        byTab: (state) => {
            const rows = { webCheck: new Map(), typoCheck: new Map() };
            for (const row of state.domains) rows[row.checkType].set(row.domain, row);
            return rows;
        },
        busy: (state) => !!state.pendingQuery || state.unCheckDomains > 0 || state.unRegisterDomains > 0,
        // The tab that owns the running query or registration; the other tab explains why it is locked.
        activeCheckType: (state) => {
            if (state.pendingQuery === "retry") return state.pendingScope;
            if (state.pendingQuery === "webCheck" || state.pendingQuery === "typoCheck") return state.pendingQuery;
            const row = state.domains.find((d) => !d.isChecked || (d.selectedRegister && d.registerStatus == null));
            return row ? row.checkType : null;
        }
    },

    actions: {
        rememberMode(checkType, mode) {
            if (!mode || !this.resultModes[checkType]) return;
            if (!this.resultModes[checkType].includes(mode)) this.resultModes[checkType].push(mode);
        },
        setCheckingDomains(newDomains, checkType, typoType) {
            if (!newDomains.length) return;
            if (this.pendingQuery === "retry") {
                const scope = this.pendingScope || this.queryTab;
                this.queryTab = scope;
                const retryDomains = new Set(newDomains.map((domain) => domain.toLowerCase()));
                for (const row of this.domains) {
                    if ((scope && row.checkType !== scope) || !retryDomains.has(row.domain)) continue;
                    row.lookupType = null;
                    row.viaProxy = false;
                    row.source = "";
                    row.queriedAt = "";
                    row.rawResponse = "";
                    row.status = null;
                    row.errorInfo = "";
                    row.errorCode = "";
                    row.registrar = "";
                    row.rawDomainStatus = [];
                    row.createdDate = null;
                    row.expiryDate = null;
                    row.nameServer = null;
                    row.domainStatus = null;
                    row.isChecked = false;
                }
                if (scope) this.rememberMode(scope, this.pendingMode);
                this.pendingQuery = null;
                this.pendingScope = null;
                this.recount();
            } else {
                this.queryTab = checkType;
                // A new query replaces only its own tab's results; the other tab keeps its evidence.
                if (this.pendingQuery === checkType) {
                    if (checkType === "webCheck") this.submittedCount = this.pendingInputCount;
                    this.clearDomains(checkType);
                    this.rememberMode(checkType, this.pendingMode);
                }
                const existingByDomain = new Map(this.domains.filter((row) => row.checkType === checkType).map((row) => [row.domain, row]));
                newDomains.forEach((domain) => {
                    const normalized = domain.toLowerCase();
                    const existing = existingByDomain.get(normalized);
                    if (existing) {
                        if (typoType) {
                            if (!Array.isArray(existing.typoTypes)) {
                                existing.typoTypes = existing.typoType ? [existing.typoType] : [];
                            }
                            if (!existing.typoTypes.includes(typoType)) {
                                existing.typoTypes.push(typoType);
                            }
                        }
                        return;
                    }
                    const created = {
                        domainID: this.nextDomainID++,
                        domain: normalized,
                        checkType: checkType,
                        typoType: typoType,
                        typoTypes: typoType ? [typoType] : [],
                        lookupType: null,
                        viaProxy: false,
                        source: "",
                        queriedAt: "",
                        rawResponse: "",
                        status: null,
                        errorInfo: "",
                        errorCode: "",
                        rawDomainStatus: [],
                        registrar: "",
                        auditId: "",
                        createdDate: null,
                        expiryDate: null,
                        nameServer: null,
                        domainStatus: null,
                        isChecked: false,
                        selectedRegister: false,
                        registerStatus: null,
                        registerRawResponse: null
                    };
                    this.domains.push(created);
                    existingByDomain.set(normalized, created);
                    this.unCheckDomains++;
                });
            }
        },
        updateCheckResult(result) {
            const name = result.domain.toLowerCase();
            const row = this.byTab[this.queryTab].get(name);
            if (!row || row.isChecked) return;
            row.status = result.registerStatus;
            row.lookupType = result.lookupType;
            row.viaProxy = Boolean(result.viaProxy);
            row.source = result.source || "";
            row.queriedAt = result.queriedAt || "";
            row.rawResponse = result.rawResponse || "";
            row.errorInfo = result.queryError;
            row.errorCode = result.errorCode || "";
            row.registrar = result.registrar || "";
            row.rawDomainStatus = result.rawDomainStatus || [];
            if (row.status === "Taken") {
                if (["whois", "rdap"].includes(row.lookupType)) {
                    row.createdDate = result.createdDate ? date.formatDate(result.createdDate, "YYYY-MM-DD") : "—";
                    row.expiryDate = result.expiryDate ? date.formatDate(result.expiryDate, "YYYY-MM-DD") : "—";
                    row.domainStatus = result.domainStatus;
                }
                row.nameServer = result.nameServer?.length ? result.nameServer.map((item) => item.toLowerCase()) : ["N/A"];
                this.checkedTakenDomains++;
            } else if (["NotFound", "Free"].includes(row.status)) this.checkedFreeDomains++;
            else if (row.status === "Unknown") this.checkedUnknownDomains++;
            else if (row.status === "Timeout") this.checkedTimeoutDomains++;
            else if (row.status === "Error") this.checkedErrorDomains++;
            row.isChecked = true;
            this.unCheckDomains--;
        },
        setRegisteringDomains(domains) {
            const ids = new Set(domains.map((row) => row.domainID));
            for (const row of this.domains) {
                if (!ids.has(row.domainID)) continue;
                row.selectedRegister = true;
                row.registerStatus = null;
                row.registerRawResponse = null;
                row.auditId = "";
                this.unRegisterDomains++;
            }
        },
        updateRegisterResult(result) {
            for (const rows of Object.values(this.byTab)) {
                const row = rows.get(result.domainName);
                if (!row?.selectedRegister || row.registerStatus != null) continue;
                row.registerStatus = result.registerStatus;
                row.registerRawResponse = result.rawResponse;
                row.auditId = result.auditId || "";
                this.unRegisterDomains--;
                break;
            }
        },
        recount() {
            this.unCheckDomains = this.domains.filter((d) => !d.isChecked).length;
            this.checkedTakenDomains = this.domains.filter((d) => d.status === "Taken").length;
            this.checkedFreeDomains = this.domains.filter((d) => ["NotFound", "Free"].includes(d.status)).length;
            this.checkedUnknownDomains = this.domains.filter((d) => d.status === "Unknown").length;
            this.checkedTimeoutDomains = this.domains.filter((d) => d.status === "Timeout").length;
            this.checkedErrorDomains = this.domains.filter((d) => d.status === "Error").length;
        },
        finishPendingRegistrations(status, message) {
            for (const domain of this.domains) {
                if (domain.selectedRegister && domain.registerStatus == null) {
                    domain.registerStatus = status;
                    domain.registerRawResponse = message;
                }
            }
            this.unRegisterDomains = 0;
        },
        stopQueries() {
            for (const d of this.domains) {
                if (!d.isChecked) {
                    d.status = "Unknown";
                    d.errorInfo = "已停止查询，可点击重查";
                    d.isChecked = true;
                }
            }
            this.pendingQuery = null;
            this.pendingScope = null;
            this.recount();
        },
        interruptQueries() {
            this.finishPendingRegistrations("outcome_unknown", "连接中断，无法确认是否已提交。请先向注册商核实订单。");
            for (const d of this.domains) {
                if (!d.isChecked) {
                    d.status = "Error";
                    d.errorInfo = "连接中断，请重查";
                    d.isChecked = true;
                }
            }
            this.pendingQuery = null;
            this.pendingScope = null;
            this.recount();
        },
        // Without a tab, clear everything (logout); with one, keep the other tab's results.
        clearDomains(checkType = null) {
            this.domains = checkType ? this.domains.filter((row) => row.checkType !== checkType) : [];
            if (checkType) this.resultModes[checkType] = [];
            else {
                this.resultModes = { webCheck: [], typoCheck: [] };
                this.typoRules = ["www", "skipLetter", "wrongHorizontalKey"];
                this.typoSuffixes = null;
                this.typoAdded = [];
                this.restoredDraft = false;
                this.submittedCount = 0;
                this.webDomainInput = "";
                this.typoDomainInput = "";
                this.webQueryType = "whoisQuery";
                this.typoQueryType = "whoisQuery";
            }
            this.unRegisterDomains = this.domains.filter((row) => row.selectedRegister && row.registerStatus == null).length;
            this.pendingQuery = null;
            this.pendingScope = null;
            this.recount();
        }
    }
});
