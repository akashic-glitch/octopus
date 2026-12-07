import { LightningElement, api, wire } from 'lwc';
import getSuggestionDetail from '@salesforce/apex/SuggestionPanelController.getSuggestionDetail';
import { changesFor, displayOf, hasValue, isTextField } from 'c/suggestionUtils';

function same(a, b) {
    return String(a ?? '') === String(b ?? '');
}

/**
 * A suggestion's payload on its record page. Before review (or for a Shadow
 * suggestion) it shows the proposed values. Once applied, each field shows
 * what the update changed on the record (previous value to applied value,
 * when the previous value was kept) and what the reviewer edited (proposed
 * value to applied value). Text fields show word diffs; other fields show
 * one line, before → after, with the reviewer's edits on the right.
 */
export default class SuggestionDetail extends LightningElement {
    @api recordId;

    detail;
    error;

    @wire(getSuggestionDetail, { suggestionId: '$recordId' })
    wired({ data, error }) {
        this.detail = data;
        this.error = error ? (error.body && error.body.message) || 'This suggestion could not be loaded.' : undefined;
    }

    get title() {
        return this.detail ? this.detail.actionLabel : 'Suggestion';
    }

    get message() {
        return this.error || (this.detail && this.detail.error);
    }

    get hasDiffs() {
        return this.fields.some((f) => f.views.some((v) => v.changes && v.changes.some((c) => c.isAdded || c.isRemoved)));
    }

    get summary() {
        const d = this.detail;
        if (!d) {
            return null;
        }
        if (!d.applied) {
            return 'Proposed values. Nothing has been applied.';
        }
        const edited = d.fields.some((f) => !same(f.value, f.finalValue));
        const parts = [edited ? 'Applied with edits.' : 'Applied as proposed.'];
        if (d.operation === 'Update' && !d.previousKept) {
            parts.push('The record\'s values before the update weren\'t kept.');
        }
        return parts.join(' ');
    }

    get fields() {
        const d = this.detail;
        if (!d) {
            return [];
        }
        return d.fields
            .filter((f) => hasValue(f.value) || hasValue(f.finalValue) || f.hasPrevious)
            .map((f) => ({ key: f.key, label: f.label, views: this.viewsFor(f, d) }));
    }

    // Text fields with text on both sides get word diffs: what the update
    // changed on the record, and what the reviewer edited. Everything else
    // gets one line, "before → after", with the reviewer's edits on the
    // right: the proposed value struck through, then the applied one.
    viewsFor(f, d) {
        const show = (v) => displayOf(f, v) || '(blank)';
        if (!d.applied) {
            return [{ key: `${f.key}-proposed`, title: 'Proposed', text: displayOf(f, f.value) }];
        }
        const edited = !same(f.value, f.finalValue);
        const wordDiff = isTextField(f) && hasValue(f.finalValue)
            && (!f.hasPrevious || hasValue(f.previousValue)) && (!edited || hasValue(f.value));

        if (wordDiff) {
            const views = [];
            if (f.hasPrevious && !same(f.previousValue, f.finalValue)) {
                views.push({ key: `${f.key}-record`, title: 'Change to the record', changes: changesFor(`${f.key}-record`, f.previousValue, f.finalValue) });
            } else {
                views.push({ key: `${f.key}-applied`, title: f.hasPrevious ? 'Record unchanged' : 'Applied', text: show(f.finalValue) });
            }
            if (edited) {
                views.push({ key: `${f.key}-edits`, title: 'Edited from the proposal', changes: changesFor(`${f.key}-edits`, f.value, f.finalValue) });
            }
            return views;
        }

        const parts = [];
        if (f.hasPrevious) {
            parts.push({ text: show(f.previousValue) }, { text: ' \u2192 ' });
        }
        if (edited) {
            parts.push({ text: show(f.value), isRemoved: true }, { text: ' ' }, { text: show(f.finalValue), isAdded: true });
        } else {
            parts.push({ text: show(f.finalValue) });
        }
        // The arrow says it's a change to the record; no heading needed.
        let title = 'Applied';
        if (f.hasPrevious) {
            title = same(f.previousValue, f.finalValue) && !edited ? 'Record unchanged' : null;
        }
        return [{
            key: `${f.key}-line`,
            title,
            changes: parts.map((p, i) => ({ key: `${f.key}-line-${i}`, isAdded: !!p.isAdded, isRemoved: !!p.isRemoved, text: p.text }))
        }];
    }
}
