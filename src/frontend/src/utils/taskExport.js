// Scan fields in place so quoted newlines and doubled quotes stay in the original CSV.
function verifyCsvPage(data, expected) {
    let pos = 0;
    function readRecord() {
        let columns = 1;
        for (;;) {
            if (data[pos] === '"') {
                pos++;
                for (;;) {
                    const end = data.indexOf('"', pos);
                    if (end === -1) throw new Error("导出 CSV 引号未闭合");
                    pos = end + 1;
                    if (data[pos] !== '"') break;
                    pos++;
                }
            } else {
                while (pos < data.length && !',\r\n"'.includes(data[pos])) pos++;
            }
            if (pos === data.length) return columns;
            if (data[pos] === ",") {
                columns++;
                pos++;
                continue;
            }
            if (data[pos] === "\r" && data[pos + 1] === "\n") pos++;
            if (data[pos] !== "\n") throw new Error("导出 CSV 字段格式异常");
            pos++;
            return columns;
        }
    }

    const width = readRecord();
    const line = pos - 1;
    if (line <= 0 || data[line] !== "\n" || !data.slice(0, line).trim()) throw new Error("导出表头异常");
    let rows = 0;
    while (pos < data.length) {
        const start = pos;
        if (readRecord() !== width || data[start] === "\n" || data[start] === "\r")
            throw new Error("导出 CSV 列数异常");
        rows++;
    }
    if (rows !== expected) throw new Error(`本页应导出 ${expected} 条，CSV 实际 ${rows} 条。`);
    return line;
}

// Input positions, not emitted rows, determine the next page. A quoted field may contain newlines.
export async function readExport(api, task, {status = "", merge = false, includeRegistrar = false, signal, progress = () => {}} = {}) {
    const id = merge ? task.parentTaskId : task.id;
    let offset = 0, childOffset = 0, expected = null, count = 0, errors = 0, header;
    let complete = task.state === "completed";
    const chunks = ["\uFEFF"];
    while (offset !== -1) {
        signal?.throwIfAborted();
        const params = { format: "csv", offset, limit: 1000 };
        if (status) params.status = status;
        if (includeRegistrar && !merge) params.includeRegistrar = true;
        if (merge) Object.assign(params, {retryTaskId: task.id, childOffset});
        const {data, headers: h} = await api.get(`/v1/tasks/${id}/export`, {
            signal, params, responseType:"text", timeout:60000
        });
        const number = (key) => {
            const n = Number(h[key]);
            if (String(h[key] ?? "").trim() === "" || !Number.isSafeInteger(n) || n < 0) throw new Error("无法核对导出行数");
            return n;
        };
        const next = h["x-next-offset"] === "-1" ? -1 : number("x-next-offset");
        if (next !== -1 && (next <= offset || next >= Number(h["x-task-total"]))) throw new Error("导出分页位置异常");
        if (includeRegistrar && !merge && h["x-include-registrar"] !== "true") throw new Error("服务器未确认注册商列");
        if (status && h["x-result-statuses"] !== status) throw new Error("服务器未确认筛选条件");
        const verified = h["x-export-verified"] === "page";
        const verifiedPage = h["x-task-state"] === "completed" && verified && h["x-export-consistency"] === "complete";
        if (!verifiedPage) complete = false;
        if (merge) {
            if (!complete || h["x-parent-task-id"] !== id || h["x-retry-task-id"] !== task.id ||
                number("x-retry-total") !== task.total || childOffset + number("x-replaced-count") !== number("x-next-child-offset"))
                throw new Error("无法核对原任务与重查清单");
            childOffset = number("x-next-child-offset");
            errors += number("x-remaining-errors");
        }
        const pageCount = h["x-result-count"] != null || verified ? number("x-result-count") : 0;
        if (complete) {
            const total = number("x-task-total");
            const target = status ? number("x-matched-total") : total;
            if ((!merge && total !== task.total) || number("x-task-completed") !== total || (expected != null && target !== expected))
                throw new Error("任务计数发生变化，请重新导出");
            expected = target;
        }
        const line = verifiedPage ? verifyCsvPage(data, pageCount) : data.indexOf("\n");
        if (line < 0 || (header && data.slice(0,line) !== header)) throw new Error("导出表头异常");
        header = data.slice(0, line);
        count += pageCount;
        chunks.push(offset === 0 ? data : data.slice(line + 1));
        if (verifiedPage && next !== -1 && !data.endsWith("\n")) chunks.push(header.endsWith("\r") ? "\r\n" : "\n");
        progress(count);
        offset = next;
    }
    if (complete && count !== expected) throw new Error(`应导出 ${expected} 条，实际 ${count} 条。请核对任务备份。`);
    if (merge && childOffset !== task.total) throw new Error("重查结果未全部合并");
    const suffix = (merge ? "-" + task.id.slice(0,8) + "-merged" : status ? "-" + status : "") + (complete ? "" : "-partial");
    return {chunks, filename: `powerwhois-${id}${suffix}.csv`, count, errors, complete};
}
