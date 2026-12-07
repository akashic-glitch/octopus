/**
 * Data and actions for the suggestionReviewPanel Lightning Web Component.
 * Approval logic lives in SuggestionService; this class only shapes data for the UI.
 */
public with sharing class SuggestionPanelController {

    public class Option {
        @AuraEnabled public String label;
        @AuraEnabled public String value;

        Option(String label, String value) {
            this.label = label;
            this.value = value;
        }
    }

    /** One editable field of a suggestion's payload, described for the UI. */
    public class FieldInput {
        @AuraEnabled public String key;
        @AuraEnabled public String label;
        // text, textarea, date, datetime, number, checkbox, picklist, multipicklist, reference
        @AuraEnabled public String type;
        @AuraEnabled public String value;
        // For a reference: the referenced record's name, to show instead of
        // its Id (null if the reviewer can't see it).
        @AuraEnabled public String displayValue;
        // For Update suggestions: the target record's value now, so the
        // reviewer can see what the proposed value replaces.
        @AuraEnabled public String currentValue;
        @AuraEnabled public Boolean required;
        @AuraEnabled public Integer maxLength;
        @AuraEnabled public List<Option> options;
        // Detail view only (getSuggestionDetail): the value applied, and for
        // an applied update the target's value just before it.
        @AuraEnabled public String finalValue;
        @AuraEnabled public String previousValue;
        @AuraEnabled public Boolean hasPrevious;
    }

    /** One suggestion with proposed, applied and previous values, for its record page. */
    public class SuggestionDetail {
        @AuraEnabled public String actionLabel;
        @AuraEnabled public String operation;
        @AuraEnabled public String status;
        @AuraEnabled public Boolean applied;
        @AuraEnabled public Boolean previousKept;
        @AuraEnabled public String error;
        @AuraEnabled public List<FieldInput> fields;
    }

    public class SuggestionView {
        @AuraEnabled public Id id;
        @AuraEnabled public String name;
        @AuraEnabled public String actionLabel;
        @AuraEnabled public String operation;
        @AuraEnabled public String rationale;
        @AuraEnabled public String evidence;
        @AuraEnabled public Decimal confidence;
        @AuraEnabled public String assignedTo;
        @AuraEnabled public Boolean canReview;
        @AuraEnabled public Boolean dismissRequiresNote;
        @AuraEnabled public Datetime createdDate;
        @AuraEnabled public String error;
        @AuraEnabled public List<FieldInput> fields;
    }

    public class PanelData {
        @AuraEnabled public List<SuggestionView> suggestions;
        @AuraEnabled public List<Option> dismissReasons;
    }

    public class ActionResult {
        @AuraEnabled public String outcome;
        @AuraEnabled public String message;
        @AuraEnabled public Id recordId;
    }

    @AuraEnabled(cacheable=true)
    public static PanelData getPanelData(Id clientId) {
        List<Suggestion__c> rows = [
            SELECT Id, Name, Action_Type__c, Rationale__c, Evidence_Quote__c, Confidence__c,
                   Assigned_To__c, Assigned_To__r.Name, Proposed_Payload__c, Error__c, CreatedDate,
                   Target_Record_Id__c
            FROM Suggestion__c
            WHERE Client__c = :clientId AND Status__c = :SuggestionService.STATUS_PENDING
            ORDER BY CreatedDate DESC
            LIMIT 50
        ];

        Set<String> keys = new Set<String>();
        for (Suggestion__c s : rows) {
            keys.add(s.Action_Type__c);
        }
        Map<String, Suggestion_Action_Type__mdt> types = SuggestionService.actionTypes(keys);
        Boolean reviewAny = FeatureManagement.checkPermission(SuggestionService.REVIEW_ANY_PERMISSION);
        Map<Id, SObject> targets = currentTargets(rows, types);

        PanelData data = new PanelData();
        data.suggestions = new List<SuggestionView>();
        for (Suggestion__c s : rows) {
            Suggestion_Action_Type__mdt t = types.get(s.Action_Type__c);
            if (t == null || t.Mode__c != 'Live') {
                continue; // switched off or shadow: practitioners don't see it
            }
            SuggestionView v = new SuggestionView();
            v.id = s.Id;
            v.name = s.Name;
            v.actionLabel = String.isNotBlank(t.MasterLabel) ? t.MasterLabel : s.Action_Type__c;
            v.operation = t.Operation__c;
            v.rationale = s.Rationale__c;
            v.evidence = s.Evidence_Quote__c;
            v.confidence = s.Confidence__c;
            v.assignedTo = s.Assigned_To__r == null ? null : s.Assigned_To__r.Name;
            v.canReview = s.Assigned_To__c == UserInfo.getUserId() || reviewAny;
            v.dismissRequiresNote = t.Dismiss_Requires_Note__c == true;
            v.createdDate = s.CreatedDate;
            v.error = s.Error__c;
            SObject target = null;
            if (t.Operation__c == 'Update') {
                target = String.isBlank(s.Target_Record_Id__c) ? null : targets.get(Id.valueOf(s.Target_Record_Id__c));
                if (target == null && String.isBlank(v.error)) {
                    v.error = 'The record this would update was not found, or you do not have access to it.';
                }
            }
            try {
                v.fields = describeFields(t, s.Proposed_Payload__c, target);
            } catch (Exception e) {
                v.fields = new List<FieldInput>();
                v.error = 'This suggestion could not be displayed: ' + e.getMessage();
            }
            data.suggestions.add(v);
        }
        nameReferences(data.suggestions);
        data.dismissReasons = options(Suggestion__c.Dismiss_Reason__c.getDescribe());
        return data;
    }

    /**
     * A suggestion's payload described for its record page: each field's
     * label and type, the proposed value, the value applied, and (for an
     * applied update) the target's value before. Any status, Shadow included:
     * it's for admins and sample reviewers as well as practitioners.
     */
    @AuraEnabled(cacheable=true)
    public static SuggestionDetail getSuggestionDetail(Id suggestionId) {
        List<Suggestion__c> rows = [
            SELECT Action_Type__c, Status__c, Proposed_Payload__c, Final_Payload__c, Previous_Values__c
            FROM Suggestion__c WHERE Id = :suggestionId
        ];
        SuggestionDetail d = new SuggestionDetail();
        d.fields = new List<FieldInput>();
        if (rows.isEmpty()) {
            d.error = 'Suggestion not found, or you do not have access to it.';
            return d;
        }
        Suggestion__c s = rows[0];
        d.status = s.Status__c;
        d.applied = String.isNotBlank(s.Final_Payload__c);
        d.previousKept = String.isNotBlank(s.Previous_Values__c);
        Suggestion_Action_Type__mdt t = SuggestionService.actionTypes(new Set<String>{ s.Action_Type__c }).get(s.Action_Type__c);
        if (t == null) {
            d.actionLabel = s.Action_Type__c;
            d.error = 'No action type named ' + s.Action_Type__c + ' is set up in the registry.';
            return d;
        }
        d.actionLabel = String.isNotBlank(t.MasterLabel) ? t.MasterLabel : s.Action_Type__c;
        d.operation = t.Operation__c;
        try {
            d.fields = describeFields(t, s.Proposed_Payload__c, null);
            Map<String, Object> finalPayload = d.applied
                ? (Map<String, Object>) JSON.deserializeUntyped(s.Final_Payload__c) : new Map<String, Object>();
            Map<String, Object> previous = d.previousKept
                ? (Map<String, Object>) JSON.deserializeUntyped(s.Previous_Values__c) : new Map<String, Object>();
            for (FieldInput f : d.fields) {
                Object fin = finalPayload.get(f.key);
                f.finalValue = fin == null ? null : String.valueOf(fin);
                f.hasPrevious = previous.containsKey(f.key);
                Object prev = previous.get(f.key);
                f.previousValue = prev == null ? null : String.valueOf(prev);
            }
            SuggestionView holder = new SuggestionView();
            holder.fields = d.fields;
            nameReferences(new List<SuggestionView>{ holder });
        } catch (Exception e) {
            d.fields = new List<FieldInput>();
            d.error = 'This suggestion could not be displayed: ' + e.getMessage();
        }
        return d;
    }

    @AuraEnabled
    public static ActionResult applySuggestion(Id suggestionId, String editsJson, Boolean confirmStale) {
        try {
            return toResult(SuggestionService.apply(suggestionId, editsJson, confirmStale == true));
        } catch (Exception e) {
            throw new AuraHandledException(e.getMessage());
        }
    }

    @AuraEnabled
    public static ActionResult dismissSuggestion(Id suggestionId, String reason, String note) {
        try {
            return toResult(SuggestionService.dismiss(suggestionId, reason, note));
        } catch (Exception e) {
            throw new AuraHandledException(e.getMessage());
        }
    }

    // ---------------------------------------------------------------- helpers

    private static ActionResult toResult(SuggestionService.Result r) {
        ActionResult res = new ActionResult();
        res.outcome = r.outcome.name();
        res.message = r.message;
        res.recordId = r.recordId;
        return res;
    }

    /**
     * Loads the current values of the records that Update suggestions would
     * change: the fields in each type's field map, with the reviewer's own
     * sharing (this class is with sharing) and field access (fields they
     * can't read are stripped and shown as blank).
     */
    private static Map<Id, SObject> currentTargets(List<Suggestion__c> rows, Map<String, Suggestion_Action_Type__mdt> types) {
        Map<String, Set<Id>> idsByObject = new Map<String, Set<Id>>();
        Map<String, Set<String>> fieldsByObject = new Map<String, Set<String>>();
        for (Suggestion__c s : rows) {
            Suggestion_Action_Type__mdt t = types.get(s.Action_Type__c);
            if (t == null || t.Operation__c != 'Update' || String.isBlank(s.Target_Record_Id__c)) {
                continue;
            }
            Schema.SObjectType objectType = Schema.getGlobalDescribe().get(t.Target_Object__c);
            if (objectType == null || String.isBlank(t.Field_Map__c)) {
                continue;
            }
            String objectName = objectType.getDescribe().getName();
            Map<String, Schema.SObjectField> fields = objectType.getDescribe().fields.getMap();
            Map<String, Object> config = (Map<String, Object>) JSON.deserializeUntyped(t.Field_Map__c);
            Map<String, Object> fieldConfig = (Map<String, Object>) config.get('fields');
            if (fieldConfig == null) {
                continue;
            }
            if (!idsByObject.containsKey(objectName)) {
                idsByObject.put(objectName, new Set<Id>());
                fieldsByObject.put(objectName, new Set<String>());
            }
            idsByObject.get(objectName).add(Id.valueOf(s.Target_Record_Id__c));
            for (String key : fieldConfig.keySet()) {
                Schema.SObjectField field = fields.get((String) ((Map<String, Object>) fieldConfig.get(key)).get('field'));
                if (field != null) {
                    // The describe's own name, never the registry's text, goes into the query.
                    fieldsByObject.get(objectName).add(field.getDescribe().getName());
                }
            }
        }

        Map<Id, SObject> result = new Map<Id, SObject>();
        for (String objectName : idsByObject.keySet()) {
            Set<Id> ids = idsByObject.get(objectName);
            List<String> fieldNames = new List<String>(fieldsByObject.get(objectName));
            fieldNames.add('Id');
            List<SObject> records = Database.query(
                'SELECT ' + String.join(fieldNames, ', ') + ' FROM ' + objectName + ' WHERE Id IN :ids'
            );
            for (SObject r : Security.stripInaccessible(AccessType.READABLE, records).getRecords()) {
                result.put(r.Id, r);
            }
        }
        return result;
    }

    /**
     * Fills displayValue on reference fields with the referenced record's
     * name (a Staff__c record's Name is the person's name), one query per
     * object, with the reviewer's own sharing and field access. A record they
     * can't see keeps showing its Id.
     */
    private static void nameReferences(List<SuggestionView> views) {
        Map<Schema.SObjectType, Set<Id>> idsByType = new Map<Schema.SObjectType, Set<Id>>();
        for (SuggestionView v : views) {
            for (FieldInput f : v.fields) {
                Id refId = asId(f);
                if (refId == null) {
                    continue;
                }
                Schema.SObjectType refType = refId.getSObjectType();
                if (!idsByType.containsKey(refType)) {
                    idsByType.put(refType, new Set<Id>());
                }
                idsByType.get(refType).add(refId);
            }
        }

        Map<Id, String> names = new Map<Id, String>();
        for (Schema.SObjectType refType : idsByType.keySet()) {
            String nameField = nameFieldOf(refType);
            if (nameField == null) {
                continue;
            }
            Set<Id> ids = idsByType.get(refType);
            List<SObject> records = Database.query(
                'SELECT Id, ' + nameField + ' FROM ' + refType.getDescribe().getName() + ' WHERE Id IN :ids'
            );
            for (SObject r : Security.stripInaccessible(AccessType.READABLE, records).getRecords()) {
                Object name = r.getPopulatedFieldsAsMap().get(nameField);
                if (name != null) {
                    names.put(r.Id, String.valueOf(name));
                }
            }
        }

        for (SuggestionView v : views) {
            for (FieldInput f : v.fields) {
                Id refId = asId(f);
                if (refId != null) {
                    f.displayValue = names.get(refId);
                }
            }
        }
    }

    /** A reference field's value as an Id, or null if it isn't one. */
    private static Id asId(FieldInput f) {
        if (f.type != 'reference' || String.isBlank(f.value)) {
            return null;
        }
        try {
            return Id.valueOf(f.value);
        } catch (Exception e) {
            return null;
        }
    }

    private static String nameFieldOf(Schema.SObjectType refType) {
        for (Schema.SObjectField field : refType.getDescribe().fields.getMap().values()) {
            Schema.DescribeFieldResult d = field.getDescribe();
            if (d.isNameField()) {
                return d.getName();
            }
        }
        return null;
    }

    /**
     * Describes each field in the registry's field map, in map order, with the
     * proposed value and, for an update, the target record's current value.
     */
    private static List<FieldInput> describeFields(Suggestion_Action_Type__mdt t, String payloadJson, SObject target) {
        List<FieldInput> result = new List<FieldInput>();
        Schema.SObjectType objectType = Schema.getGlobalDescribe().get(t.Target_Object__c);
        if (objectType == null || String.isBlank(t.Field_Map__c)) {
            return result;
        }
        Map<String, Schema.SObjectField> fields = objectType.getDescribe().fields.getMap();
        Map<String, Object> config = (Map<String, Object>) JSON.deserializeUntyped(t.Field_Map__c);
        Map<String, Object> fieldConfig = (Map<String, Object>) config.get('fields');
        Map<String, Object> payload = String.isBlank(payloadJson)
            ? new Map<String, Object>()
            : (Map<String, Object>) JSON.deserializeUntyped(payloadJson);
        if (fieldConfig == null) {
            return result;
        }

        for (String key : fieldConfig.keySet()) {
            Map<String, Object> cfg = (Map<String, Object>) fieldConfig.get(key);
            Schema.SObjectField field = fields.get((String) cfg.get('field'));
            if (field == null) {
                continue;
            }
            Schema.DescribeFieldResult d = field.getDescribe();
            FieldInput f = new FieldInput();
            f.key = key;
            f.label = d.getLabel();
            f.required = cfg.get('required') == true;
            Object raw = payload.get(key);
            f.value = raw == null ? null : String.valueOf(raw);
            if (target != null && target.getPopulatedFieldsAsMap().containsKey(d.getName())) {
                f.currentValue = asText(target.get(d.getName()), d.getType());
            }

            switch on d.getType() {
                when TEXTAREA {
                    f.type = 'textarea';
                    f.maxLength = d.getLength();
                }
                when DATE {
                    f.type = 'date';
                }
                when DATETIME {
                    f.type = 'datetime';
                }
                when BOOLEAN {
                    f.type = 'checkbox';
                }
                when INTEGER, DOUBLE, CURRENCY, PERCENT {
                    f.type = 'number';
                }
                when PICKLIST {
                    f.type = 'picklist';
                    f.options = options(d);
                }
                when MULTIPICKLIST {
                    f.type = 'multipicklist';
                    f.options = options(d);
                }
                when REFERENCE {
                    f.type = 'reference'; // shown read-only; filled by Octopus
                }
                when else {
                    f.type = 'text';
                    f.maxLength = d.getLength();
                }
            }
            result.add(f);
        }
        return result;
    }

    /**
     * A field value as text in the same form as proposed payload values (ISO
     * dates). Goes by the field's type: in Apex a Date is also a Datetime.
     */
    private static String asText(Object value, Schema.DisplayType type) {
        if (value == null) {
            return null;
        }
        if (type == Schema.DisplayType.DATE) {
            return String.valueOf((Date) value);
        }
        if (type == Schema.DisplayType.DATETIME) {
            return ((Datetime) value).formatGmt('yyyy-MM-dd\'T\'HH:mm:ss\'Z\'');
        }
        return String.valueOf(value);
    }

    private static List<Option> options(Schema.DescribeFieldResult d) {
        List<Option> result = new List<Option>();
        for (Schema.PicklistEntry entry : d.getPicklistValues()) {
            if (entry.isActive()) {
                result.add(new Option(entry.getLabel(), entry.getValue()));
            }
        }
        return result;
    }
}
