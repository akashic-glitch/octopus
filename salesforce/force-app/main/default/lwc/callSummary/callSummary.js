import { LightningElement, api, wire } from 'lwc';
import getSummaries from '@salesforce/apex/CallSummaryController.getSummaries';

// Shows Baby Shark's summary of the call logged under this Task. Many Tasks
// have no call log, or one without a summary: then nothing is shown. Errors
// hide the component too (there's nothing staff could do about them here);
// they're never logged, since a summary is health information.
export default class CallSummary extends LightningElement {
    @api recordId;
    summaries = [];

    @wire(getSummaries, { taskId: '$recordId' })
    wired({ data }) {
        this.summaries = (data || []).map((s) => ({ ...s, url: '/' + s.callLogId, notRelevant: s.relevant === false }));
    }

    get hasSummaries() {
        return this.summaries.length > 0;
    }

    get several() {
        return this.summaries.length > 1;
    }
}
