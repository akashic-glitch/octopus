import { LightningElement, api, wire } from 'lwc';
import { refreshApex } from '@salesforce/apex';
import { ShowToastEvent } from 'lightning/platformShowToastEvent';
import { NavigationMixin } from 'lightning/navigation';
import { notifyRecordUpdateAvailable } from 'lightning/uiRecordApi';
import getPanelData from '@salesforce/apex/SuggestionPanelController.getPanelData';
import applySuggestion from '@salesforce/apex/SuggestionPanelController.applySuggestion';
import dismissSuggestion from '@salesforce/apex/SuggestionPanelController.dismissSuggestion';
import { diffWords } from './diff';

const INPUT_TYPES = { text: 'text', date: 'date', datetime: 'datetime', number: 'number' };

function reduceError(err) {
    if (!err) {
        return 'Unknown error';
    }
    if (Array.isArray(err.body)) {
        return err.body.map((e) => e.message).join(', ');
    }
    if (err.body && err.body.message) {
        return err.body.message;
    }
    return err.message || String(err);
}

function hasValue(value) {
    return value !== null && value !== undefined && value !== '';
}

function displayOf(field, value) {
    if (!hasValue(value)) {
        return '';
    }
    if (field.type === 'reference') {
        // The record's name when the controller found it; the Id otherwise.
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

export default class SuggestionReviewPanel extends NavigationMixin(LightningElement) {
    @api recordId;

    wiredResult;
    panelData;
    error;
    // Per-suggestion UI state, keyed by suggestion Id:
    // { mode: 'view' | 'edit' | 'dismiss', edits, reason, note, busy, stale, message }
    uiState = {};

    @wire(getPanelData, { clientId: '$recordId' })
    wiredPanel(result) {
        this.wiredResult = result;
        if (result.data) {
            this.panelData = result.data;
            this.error = undefined;
        } else if (result.error) {
            this.error = reduceError(result.error);
        }
    }

    // ------------------------------------------------------------ view model

    get loading() {
        return !this.panelData && !this.error;
    }

    get count() {
        return this.panelData ? this.panelData.suggestions.length : 0;
    }

    get hasSuggestions() {
        return this.count > 0;
    }

    get title() {
        return `Suggestions (${this.count})`;
    }

    get dismissReasons() {
        return this.panelData ? this.panelData.dismissReasons : [];
    }

    get cards() {
        if (!this.panelData) {
            return [];
        }
        return this.panelData.suggestions.map((s) => {
            const st = this.uiState[s.id] || {};
            const mode = st.mode || 'view';
            const edits = st.edits || {};
            const isUpdate = s.operation === 'Update';
            const fields = s.fields.map((f) => this.decorateField(f, edits, isUpdate));
            const message = st.message || s.error;
            return {
                ...s,
                fields,
                visibleFields: fields.filter((f) => f.hasValue),
                confidenceText: hasValue(s.confidence) ? `${Math.round(s.confidence * 100)}% confidence` : null,
                isView: mode === 'view',
                isEdit: mode === 'edit',
                isDismiss: mode === 'dismiss',
                busy: !!st.busy,
                stale: !!st.stale,
                message,
                messageClass: st.stale
                    ? 'slds-text-color_default slds-theme_warning slds-p-around_x-small slds-m-vertical_x-small'
                    : 'slds-text-color_error slds-m-vertical_x-small',
                reason: st.reason,
                note: st.note,
                noteRequired: s.dismissRequiresNote || st.reason === 'Other',
                cannotReview: !s.canReview,
                actionDisabled: !!st.busy || !s.canReview,
                applyLabel: st.stale ? 'Apply anyway' : mode === 'edit' ? 'Apply with edits' : 'Apply'
            };
        });
    }

    // For an update, each field also shows the target record's value now,
    // so the reviewer can see what the proposed value replaces. A text field
    // with text already in it shows one merged text instead, with what the
    // update adds and removes marked: it replaces the whole field, and a
    // reworded line is easy to miss in two long texts.
    decorateField(field, edits, isUpdate) {
        const value = Object.prototype.hasOwnProperty.call(edits, field.key) ? edits[field.key] : field.value;
        const isText = field.type === 'text' || field.type === 'textarea';
        const showDiff = isUpdate && isText && hasValue(value) && hasValue(field.currentValue)
            && String(value) !== String(field.currentValue);
        const changes = showDiff
            ? diffWords(field.currentValue, value).map((s, i) => ({
                key: `${field.key}-${i}`,
                text: s.text,
                isAdded: s.kind === 'added',
                isRemoved: s.kind === 'removed'
            }))
            : [];
        return {
            ...field,
            value,
            hasValue: hasValue(value),
            displayValue: displayOf(field, value),
            showDiff,
            changes,
            showCurrent: isUpdate && field.type !== 'reference' && !showDiff,
            currentDisplay: displayOf(field, field.currentValue) || '(blank)',
            isTextarea: field.type === 'textarea',
            isPicklist: field.type === 'picklist',
            isMultipicklist: field.type === 'multipicklist',
            isCheckbox: field.type === 'checkbox',
            isReadOnly: field.type === 'reference',
            inputType: INPUT_TYPES[field.type] || 'text',
            checked: value === true || value === 'true',
            multiValue: field.type === 'multipicklist' && hasValue(value) ? String(value).split(';') : []
        };
    }

    // ---------------------------------------------------------------- state

    setState(id, patch) {
        this.uiState = { ...this.uiState, [id]: { ...(this.uiState[id] || {}), ...patch } };
    }

    clearState(id) {
        const next = { ...this.uiState };
        delete next[id];
        this.uiState = next;
    }

    findSuggestion(id) {
        return this.panelData.suggestions.find((s) => s.id === id);
    }

    /** Only the values the practitioner actually changed, or null if none. */
    changedEdits(id) {
        const st = this.uiState[id] || {};
        const edits = st.edits || {};
        const original = this.findSuggestion(id);
        const changed = {};
        Object.keys(edits).forEach((key) => {
            const field = original.fields.find((f) => f.key === key);
            const before = field ? field.value : undefined;
            if (String(edits[key] ?? '') !== String(before ?? '')) {
                changed[key] = edits[key];
            }
        });
        return Object.keys(changed).length ? changed : null;
    }

    // -------------------------------------------------------------- handlers

    handleRefresh() {
        return refreshApex(this.wiredResult);
    }

    handleEdit(event) {
        this.setState(event.target.dataset.id, { mode: 'edit', message: null });
    }

    handleDismissStart(event) {
        this.setState(event.target.dataset.id, { mode: 'dismiss', message: null, stale: false });
    }

    handleCancel(event) {
        this.clearState(event.target.dataset.id);
    }

    handleFieldChange(event) {
        const { id, key, type } = event.target.dataset;
        let value;
        if (type === 'checkbox') {
            value = event.target.checked;
        } else if (type === 'multipicklist') {
            value = (event.detail.value || []).join(';');
        } else {
            value = event.target.value;
        }
        const st = this.uiState[id] || {};
        this.setState(id, { edits: { ...(st.edits || {}), [key]: value } });
    }

    handleReasonChange(event) {
        this.setState(event.target.dataset.id, { reason: event.detail.value });
    }

    handleNoteChange(event) {
        this.setState(event.target.dataset.id, { note: event.target.value });
    }

    async handleApply(event) {
        const id = event.target.dataset.id;
        const st = this.uiState[id] || {};
        const suggestion = this.findSuggestion(id);
        const edits = this.changedEdits(id);
        this.setState(id, { busy: true, message: null });
        try {
            const result = await applySuggestion({
                suggestionId: id,
                editsJson: edits ? JSON.stringify(edits) : null,
                confirmStale: !!st.stale
            });
            switch (result.outcome) {
                case 'APPLIED':
                    await this.toastWithLink(suggestion, result.recordId);
                    this.clearState(id);
                    await this.refreshAll();
                    break;
                case 'STALE':
                    this.setState(id, { busy: false, stale: true, message: result.message });
                    break;
                case 'ALREADY_HANDLED':
                    this.toast('info', 'Already handled', result.message);
                    this.clearState(id);
                    await this.refreshAll();
                    break;
                default:
                    this.setState(id, { busy: false, message: result.message });
            }
        } catch (err) {
            this.setState(id, { busy: false, message: reduceError(err) });
        }
    }

    async handleDismissConfirm(event) {
        const id = event.target.dataset.id;
        const st = this.uiState[id] || {};
        this.setState(id, { busy: true, message: null });
        try {
            const result = await dismissSuggestion({
                suggestionId: id,
                reason: st.reason || null,
                note: st.note || null
            });
            if (result.outcome === 'DISMISSED' || result.outcome === 'ALREADY_HANDLED') {
                this.toast('success', 'Suggestion dismissed', '');
                this.clearState(id);
                await this.refreshAll();
            } else {
                this.setState(id, { busy: false, message: result.message });
            }
        } catch (err) {
            this.setState(id, { busy: false, message: reduceError(err) });
        }
    }

    // --------------------------------------------------------------- helpers

    async refreshAll() {
        await refreshApex(this.wiredResult);
        // Lets the Account page's related lists (e.g. Risks) pick up the new record.
        notifyRecordUpdateAvailable([{ recordId: this.recordId }]);
    }

    toast(variant, title, message) {
        this.dispatchEvent(new ShowToastEvent({ variant, title, message }));
    }

    async toastWithLink(suggestion, recordId) {
        const verb = suggestion.operation === 'Update' ? 'updated' : 'created';
        if (!recordId) {
            this.toast('success', `${suggestion.actionLabel}: ${verb}`, '');
            return;
        }
        const url = await this[NavigationMixin.GenerateUrl]({
            type: 'standard__recordPage',
            attributes: { recordId, actionName: 'view' }
        });
        this.dispatchEvent(
            new ShowToastEvent({
                variant: 'success',
                title: `${suggestion.actionLabel}: ${verb}`,
                message: '{0}',
                messageData: [{ url, label: 'Open record' }]
            })
        );
    }
}
