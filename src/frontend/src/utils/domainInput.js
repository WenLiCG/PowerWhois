export function normalizeDomainInput(value) {
    return (value || "").trim().replace(/[。．｡]/g, ".").replace(/([^.])\.$/, "$1").toLowerCase();
}

export function isPlainDomainInput(value) {
    return value.includes(".") && !/[\s/:?#]/.test(value) && value.split(".").every(Boolean);
}

// Only used by the explicit preview. Normal submissions keep strict, one-domain-per-line semantics.
export function previewDomains(text) {
    const domains = new Set();
    const invalid = [];
    for (const [index, raw] of text.split(/\r?\n/).entries()) {
        const line = raw.trim();
        if (!line) continue;
        const urlLine = /^https?:\/\//i.test(line);
        const entries = urlLine ? [line] : line.split(/[\s,;，；、]+/).filter(Boolean);
        try {
            if (!entries.length) throw new Error();
            const names = entries.map((entry) => {
                const value = normalizeDomainInput(entry);
                if (urlLine ? /\s|\\/.test(entry) : !isPlainDomainInput(value)) throw new Error();
                const url = new URL(urlLine ? entry : "https://" + value);
                const authority = entry.replace(/^https?:\/\//i, "").split(/[/?#]/, 1)[0];
                if (!authority || url.username || url.password || /[@%\\]/.test(authority)) throw new Error();
                const name = normalizeDomainInput(url.hostname);
                if (!isPlainDomainInput(name) || name.length > 253 || /^\d+(\.\d+){3}$/.test(name) ||
                    name.split(".").some((part) => part.length > 63 || !/^[a-z0-9-]+$/.test(part) || /^-|-$/.test(part))) throw new Error();
                return name;
            });
            for (const name of names) domains.add(name);
        } catch {
            invalid.push({ line: index + 1, raw });
        }
    }
    return { domains: [...domains], invalid };
}
