/**
 * Baby Shark's call summaries for the callSummary component on Task pages:
 * the summaries on the Dialpad call logs linked to a Task. Read-only, with
 * the viewer's own access (sharing and field permissions; staff get the
 * fields through the Call_Summary_Read permission set).
 *
 * Not every call Task has a call log, and not every log has a summary (too
 * short, missed, anonymous, or not summarised yet): then there's nothing to
 * show, and the component hides itself.
 */
public with sharing class CallSummaryController {

    /** At most this many logs for one Task (a transferred call can have several). */
    @TestVisible private static final Integer MAX_LOGS = 10;

    public class CallSummary {
        @AuraEnabled public Id callLogId;
        @AuraEnabled public String summary;
        @AuraEnabled public String classification; // the picklist label
        @AuraEnabled public Boolean relevant; // Baby Shark's judgement: does Octopus read it?
        @AuraEnabled public Datetime summarisedAt;
        @AuraEnabled public Datetime timeOfCall;
    }

    @AuraEnabled(cacheable=true)
    public static List<CallSummary> getSummaries(Id taskId) {
        List<CallSummary> out = new List<CallSummary>();
        if (taskId == null || !canRead()) {
            return out;
        }
        // Dialpad may store the Task's Id in either form. SOQL compares text
        // without regard to case, and a 15-character Id is case-sensitive,
        // so the match is checked again exactly below.
        String id18 = String.valueOf(taskId);
        String id15 = id18.left(15);
        List<String> ids = new List<String>{ id18, id15 };
        for (Dialpad__Call_Log__c log : [
            SELECT Id, Dialpad__Linked_Task_ID__c, Call_Summary__c, toLabel(Call_Classification__c),
                   Call_Relevant__c, Call_Summarised_At__c, Dialpad__Time_of_Call__c
            FROM Dialpad__Call_Log__c
            WHERE Dialpad__Linked_Task_ID__c IN :ids
              AND Call_Summarised_At__c != null
            WITH USER_MODE
            ORDER BY Dialpad__Time_of_Call__c DESC NULLS LAST, Id
            LIMIT :MAX_LOGS
        ]) {
            String linked = log.Dialpad__Linked_Task_ID__c;
            if (String.isBlank(log.Call_Summary__c) || !(id18.equals(linked) || id15.equals(linked))) {
                continue;
            }
            CallSummary s = new CallSummary();
            s.callLogId = log.Id;
            s.summary = log.Call_Summary__c;
            s.classification = log.Call_Classification__c;
            s.relevant = log.Call_Relevant__c;
            s.summarisedAt = log.Call_Summarised_At__c;
            s.timeOfCall = log.Dialpad__Time_of_Call__c;
            out.add(s);
        }
        return out;
    }

    /** Whether the viewer can read the call log fields shown. */
    @TestVisible
    private static Boolean canRead() {
        Schema.DescribeSObjectResult d = Schema.SObjectType.Dialpad__Call_Log__c;
        if (!d.isAccessible()) {
            return false;
        }
        Map<String, Schema.SObjectField> fields = d.fields.getMap();
        for (String f : new List<String>{
            'Dialpad__Linked_Task_ID__c', 'Dialpad__Time_of_Call__c',
            'Call_Summary__c', 'Call_Classification__c', 'Call_Relevant__c', 'Call_Summarised_At__c'
        }) {
            if (!fields.get(f).getDescribe().isAccessible()) {
                return false;
            }
        }
        return true;
    }
}
