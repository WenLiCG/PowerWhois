// Query status and the outcome of an actual registrar order are independent.
export function registrationBlock(row, bulk = false) {
    if (!row?.isChecked) return "查询尚未完成";
    if (!row.lookupType || row.lookupType.toLowerCase() === "dns") return "请先用 WHOIS 或 RDAP 复核";
    if (row.status === "Taken") return "域名已注册";
    if (!["NotFound", "Free"].includes(row.status)) return "结果不确定，请先重新查询";
    if (row.registerStatus === "success") return "已经注册成功";
    if (row.registerStatus === "failed") return bulk ? "上次注册失败，请核对订单后手动勾选" : "";
    if (row.selectedRegister || row.registerStatus) return "订单待核实，请先联系注册商";
    return "";
}
