// Shared by suggestionReviewPanel and suggestionDetail: showing payload
// values, and a word-level diff between two versions of a text, so a reviewer
// sees exactly what an update changes. An update replaces the whole field,
// and a reworded line in a long text is easy to miss when the two versions
// are shown one above the other.

export function hasValue(value) {
    return value !== null && value !== undefined && value !== '';
}

/**
 * A payload value as the reviewer should read it: Yes/No, picklist labels,
 * and for a reference the record's name when the controller found it (the
 * name belongs to field.value, the proposed value).
 */
export function displayOf(field, value) {
    if (!hasValue(value)) {
        return '';
    }
    if (field.type === 'reference') {
        return value === field.value && field.displayValue ? field.displayValue : String(value);
    }
    if (field.type === 'checkbox') {
        return value === true || value === 'true' ? 'Yes' : 'No';
    }
    if (field.type === 'picklist' || field.type === 'multipicklist') {
        return String(value)
            .split(';')
            .map((v) => {
                const option = (field.options || []).find((o) => o.value === v);
                return option ? option.label : v;
            })
            .join(', ');
    }
    return String(value);
}

/** Text and long-text fields get a word diff; other types are shown whole. */
export function isTextField(field) {
    return field.type === 'text' || field.type === 'textarea';
}

/** Diff segments with keys and flags, ready for a template. */
export function changesFor(keyPrefix, before, after) {
    return diffWords(before, after).map((s, i) => ({
        key: `${keyPrefix}-${i}`,
        text: s.text,
        isAdded: s.kind === 'added',
        isRemoved: s.kind === 'removed'
    }));
}

// Above this many cells (changed words before x after), the changed middle
// is shown as one removed block and one added block instead of word by
// word: the table would be too big for the browser.
const MAX_CELLS = 2000000;

// Words and the whitespace between them, so the text rebuilds exactly.
function tokens(text) {
    return String(text ?? '').split(/(\s+)/).filter((t) => t !== '');
}

function push(segments, kind, text) {
    const last = segments[segments.length - 1];
    if (last && last.kind === kind) {
        last.text += text;
    } else {
        segments.push({ kind, text });
    }
}

// Longest common subsequence of two token lists; returns the edit script.
function lcsDiff(a, b, segments) {
    const n = a.length;
    const m = b.length;
    // lengths[i][j] = LCS length of a[i..] and b[j..], one flat array.
    const width = m + 1;
    const lengths = new Uint32Array((n + 1) * width);
    for (let i = n - 1; i >= 0; i--) {
        for (let j = m - 1; j >= 0; j--) {
            lengths[i * width + j] = a[i] === b[j]
                ? lengths[(i + 1) * width + j + 1] + 1
                : Math.max(lengths[(i + 1) * width + j], lengths[i * width + j + 1]);
        }
    }
    let i = 0;
    let j = 0;
    while (i < n && j < m) {
        if (a[i] === b[j]) {
            push(segments, 'same', a[i]);
            i++;
            j++;
        } else if (lengths[(i + 1) * width + j] >= lengths[i * width + j + 1]) {
            push(segments, 'removed', a[i++]);
        } else {
            push(segments, 'added', b[j++]);
        }
    }
    while (i < n) {
        push(segments, 'removed', a[i++]);
    }
    while (j < m) {
        push(segments, 'added', b[j++]);
    }
}

/**
 * Segments of { kind: 'same' | 'added' | 'removed', text } that, read in
 * order without the removed ones, give the proposed text, and without the
 * added ones, the current text.
 */
export function diffWords(current, proposed) {
    const a = tokens(current);
    const b = tokens(proposed);
    let start = 0;
    while (start < a.length && start < b.length && a[start] === b[start]) {
        start++;
    }
    let endA = a.length;
    let endB = b.length;
    while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) {
        endA--;
        endB--;
    }

    const segments = [];
    if (start > 0) {
        push(segments, 'same', a.slice(0, start).join(''));
    }
    const midA = a.slice(start, endA);
    const midB = b.slice(start, endB);
    if (midA.length * midB.length > MAX_CELLS) {
        push(segments, 'removed', midA.join(''));
        push(segments, 'added', midB.join(''));
    } else {
        lcsDiff(midA, midB, segments);
    }
    if (endA < a.length) {
        push(segments, 'same', a.slice(endA).join(''));
    }
    return tidy(segments);
}

// Whitespace on its own between two changes reads better inside them: "old
// words" -> "new words" shows as one removal and one addition, not a word,
// a kept space, and a word.
function tidy(segments) {
    const out = [];
    segments.forEach((s, k) => {
        const prev = out[out.length - 1];
        const next = segments[k + 1];
        if (s.kind === 'same' && /^\s+$/.test(s.text) && prev && prev.kind !== 'same' && next && next.kind !== 'same') {
            // Keep the space in both versions: once removed, once added.
            out.push({ kind: 'removed', text: s.text }, { kind: 'added', text: s.text });
            return;
        }
        out.push({ ...s });
    });
    // Group each run of changes as removals then additions, and merge.
    const merged = [];
    let removed = '';
    let added = '';
    const flush = () => {
        if (removed) {
            merged.push({ kind: 'removed', text: removed });
        }
        if (added) {
            merged.push({ kind: 'added', text: added });
        }
        removed = '';
        added = '';
    };
    for (const s of out) {
        if (s.kind === 'removed') {
            removed += s.text;
        } else if (s.kind === 'added') {
            added += s.text;
        } else {
            flush();
            merged.push(s);
        }
    }
    flush();
    return merged;
}
