/**
 * Applies or dismisses Octopus suggestions on behalf of the current user.
 *
 * Entry points for Flow, Lightning and the mobile app are the two invocable
 * wrappers, SuggestionApplyAction and SuggestionDismissAction. This class holds
 * the logic so both behave identically wherever a suggestion is reviewed.
 *
 * Runs "with sharing": a user can only act on suggestions they can see, and the
 * target record is created in user mode (their object, field and sharing access).
 */
public with sharing class SuggestionService {

    // API values of the Suggestion__c.Status__c picklist. Change here if yours differ.
    public static final String STATUS_PENDING = 'Pending';
    public static final String STATUS_ACCEPTED = 'Accepted';
    public static final String STATUS_ACCEPTED_WITH_EDITS = 'Accepted with edits';
    public static final String STATUS_DISMISSED = 'Dismissed';
    public static final String STATUS_SHADOW = 'Shadow';
    public static final String STATUS_SUPERSEDED = 'Superseded';

    // Custom permission that lets someone review suggestions assigned to others
    // (e.g. team leads covering leave). Create it in Setup > Custom Permissions.
    public static final String REVIEW_ANY_PERMISSION = 'Octopus_Review_Any';

    public enum Outcome { APPLIED, DISMISSED, ALREADY_HANDLED, STALE, INVALID, NOT_ALLOWED, ERROR }

    public class Result {
        public Outcome outcome { get; private set; }
        public String message { get; private set; }
        public Id recordId { get; private set; }

        public Result(Outcome outcome, String message, Id recordId) {
            this.outcome = outcome;
            this.message = message;
            this.recordId = recordId;
        }
    }

    public class SuggestionException extends Exception {}

    // Tests inject registry entries here, because custom metadata can't be inserted in tests.
    @TestVisible
    private static Map<String, Suggestion_Action_Type__mdt> registryOverride;

    // ------------------------------------------------------------------ apply

    /**
     * Creates or updates the target record a suggestion proposes.
     *
     * @param suggestionId  the Suggestion__c to apply
     * @param editsJson     optional JSON object of changed payload values; merged over
     *                      the proposed payload, so the UI only needs to send what changed
     * @param confirmStale  true once the practitioner has seen the "source has changed" warning
     */
    public static Result apply(Id suggestionId, String editsJson, Boolean confirmStale) {
        // 1. Lock the suggestion so two devices can't apply it at once.
        Suggestion__c s = lockSuggestion(suggestionId);
        Result blocked = checkReviewable(s);
        if (blocked != null) {
            return blocked;
        }

        Suggestion_Action_Type__mdt actionType = actionType(s.Action_Type__c);
        if (actionType == null) {
            return new Result(Outcome.INVALID,
                'No action type named ' + s.Action_Type__c + ' is set up in the registry.', null);
        }
        if (actionType.Mode__c == 'Off') {
            return new Result(Outcome.INVALID, s.Action_Type__c + ' is switched off in the registry.', null);
        }

        // 2. Warn if the note changed after Octopus read it.
        if (confirmStale != true && isSourceStale(s)) {
            return new Result(Outcome.STALE,
                'The source record has changed since this suggestion was made. Confirm to apply it anyway.', null);
        }

        // 3. Merge edits over the proposal and build the target record.
        Map<String, Object> proposed;
        Map<String, Object> finalPayload;
        SObject record;
        try {
            proposed = parseObject(s.Proposed_Payload__c, 'Proposed payload');
            finalPayload = proposed.clone();
            if (String.isNotBlank(editsJson)) {
                finalPayload.putAll(parseObject(editsJson, 'Edits'));
            }
            record = buildRecord(actionType, s, finalPayload);
        } catch (SuggestionException e) {
            return new Result(Outcome.INVALID, e.getMessage(), null);
        }
        Boolean edited = !finalPayload.equals(proposed);

        // 4 and 5. Write the record as the user, then record the outcome. All or nothing.
        Savepoint sp = Database.setSavepoint();
        try {
            String previousJson = null;
            if (record.Id == null) {
                insert as user record;
            } else {
                previousJson = previousValues(actionType, record);
                update as user record;
            }
            new Bookkeeper().markApplied(s.Id, edited, JSON.serialize(finalPayload), previousJson, record.Id);
            return new Result(Outcome.APPLIED, null, record.Id);
        } catch (Exception e) {
            Database.rollback(sp);
            new Bookkeeper().recordError(s.Id, e.getMessage());
            return new Result(Outcome.ERROR, e.getMessage(), null);
        }
    }

    // ---------------------------------------------------------------- dismiss

    /**
     * Dismisses a suggestion. A reason is always required; a note is required for
     * reason "Other" and for any type flagged Dismiss_Requires_Note__c.
     * Escalation (Escalate_On_Dismiss__c) is handled by a record-triggered Flow on
     * Suggestion__c, so who gets notified stays configurable without code.
     */
    public static Result dismiss(Id suggestionId, String reason, String note) {
        Suggestion__c s = lockSuggestion(suggestionId);
        Result blocked = checkReviewable(s);
        if (blocked != null) {
            return blocked;
        }

        if (String.isBlank(reason)
                || !isActivePicklistValue(Suggestion__c.Dismiss_Reason__c.getDescribe(), reason)) {
            return new Result(Outcome.INVALID, 'Choose a reason for dismissing this suggestion.', null);
        }

        Suggestion_Action_Type__mdt actionType = actionType(s.Action_Type__c);
        Boolean noteRequired = reason == 'Other'
            || actionType == null
            || actionType.Dismiss_Requires_Note__c == true;
        if (noteRequired && String.isBlank(note)) {
            return new Result(Outcome.INVALID, 'Add a short note explaining why this is being dismissed.', null);
        }
        if (note != null && note.length() > 255) {
            return new Result(Outcome.INVALID, 'Keep the note under 255 characters.', null);
        }

        new Bookkeeper().markDismissed(s.Id, reason, note);
        return new Result(Outcome.DISMISSED, null, null);
    }

    // ---------------------------------------------------------------- checks

    private static Suggestion__c lockSuggestion(Id suggestionId) {
        List<Suggestion__c> rows = [
            SELECT Id, Status__c, Action_Type__c, Assigned_To__c, Client__c,
                   Source_Record_Id__c, Source_Version__c, Target_Record_Id__c,
                   Proposed_Payload__c
            FROM Suggestion__c
            WHERE Id = :suggestionId
            FOR UPDATE
        ];
        return rows.isEmpty() ? null : rows[0];
    }

    private static Result checkReviewable(Suggestion__c s) {
        if (s == null) {
            return new Result(Outcome.NOT_ALLOWED, 'Suggestion not found, or you do not have access to it.', null);
        }
        if (s.Status__c != STATUS_PENDING) {
            return new Result(Outcome.ALREADY_HANDLED,
                'This suggestion is no longer pending (' + s.Status__c + ').', null);
        }
        Boolean isAssignee = s.Assigned_To__c == UserInfo.getUserId();
        if (!isAssignee && !FeatureManagement.checkPermission(REVIEW_ANY_PERMISSION)) {
            return new Result(Outcome.NOT_ALLOWED, 'This suggestion is assigned to another practitioner.', null);
        }
        return null;
    }

    private static Boolean isSourceStale(Suggestion__c s) {
        if (s.Source_Version__c == null || String.isBlank(s.Source_Record_Id__c)) {
            return false;
        }
        Id sourceId = Id.valueOf(s.Source_Record_Id__c);
        // The object name comes from the Id itself, never from free text, so the query is safe.
        String objectName = sourceId.getSObjectType().getDescribe().getName();
        List<SObject> rows = Database.query(
            'SELECT LastModifiedDate FROM ' + objectName + ' WHERE Id = :sourceId');
        if (rows.isEmpty()) {
            return true; // source deleted, or no longer visible to this user
        }
        Datetime current = (Datetime) rows[0].get('LastModifiedDate');
        // 1 second of tolerance in case the stored version lost its milliseconds.
        return current.getTime() - s.Source_Version__c.getTime() > 1000;
    }

    private static Suggestion_Action_Type__mdt actionType(String key) {
        if (String.isBlank(key)) {
            return null;
        }
        return actionTypes(new Set<String>{ key }).get(key);
    }

    /**
     * Registry entries by key (the record's API name). Used by the review panel to
     * load every type it needs in one query.
     */
    public static Map<String, Suggestion_Action_Type__mdt> actionTypes(Set<String> keys) {
        Map<String, Suggestion_Action_Type__mdt> result = new Map<String, Suggestion_Action_Type__mdt>();
        if (keys == null || keys.isEmpty()) {
            return result;
        }
        if (registryOverride != null) {
            for (String key : keys) {
                if (registryOverride.containsKey(key)) {
                    result.put(key, registryOverride.get(key));
                }
            }
            return result;
        }
        // SOQL rather than getInstance(): getInstance() cuts long text fields
        // (Field_Map__c) off at 255 characters.
        for (Suggestion_Action_Type__mdt t : [
            SELECT DeveloperName, MasterLabel, Target_Object__c, Operation__c, Field_Map__c, Mode__c,
                   Dismiss_Requires_Note__c, Escalate_On_Dismiss__c
            FROM Suggestion_Action_Type__mdt
            WHERE DeveloperName IN :keys
        ]) {
            result.put(t.DeveloperName, t);
        }
        return result;
    }

    // ---------------------------------------------------------- record build

    /**
     * Turns a payload into an SObject using the registry's Field_Map__c, e.g.
     *
     * {
     *   "fields": {
     *     "title":    { "field": "Name",         "required": true },
     *     "severity": { "field": "Severity__c",  "required": true },
     *     "reviewBy": { "field": "Review_Date__c" }
     *   },
     *   "clientField": "Client__c",          // set from Suggestion__c.Client__c
     *   "sourceField": "Session_Note__c",    // set from Source_Record_Id__c
     *   "defaults":    { "Origin": "Octopus" },
     *   "ownerQueue":  "Customer_Service"    // queue DeveloperName, for Cases
     * }
     *
     * Payload keys not listed under "fields" are rejected, so the model can never
     * write to a field the registry doesn't allow.
     */
    @TestVisible
    private static SObject buildRecord(Suggestion_Action_Type__mdt actionType, Suggestion__c s,
                                       Map<String, Object> payload) {
        Schema.SObjectType objectType = Schema.getGlobalDescribe().get(actionType.Target_Object__c);
        if (objectType == null) {
            throw new SuggestionException('Unknown target object: ' + actionType.Target_Object__c);
        }
        Map<String, Schema.SObjectField> fields = objectType.getDescribe().fields.getMap();
        Map<String, Object> config = parseObject(actionType.Field_Map__c, 'Field map');
        Map<String, Object> fieldConfig = (Map<String, Object>) config.get('fields');
        if (fieldConfig == null) {
            throw new SuggestionException('The registry entry has no "fields" map.');
        }

        Boolean isCreate = actionType.Operation__c != 'Update';
        SObject record;
        if (isCreate) {
            record = objectType.newSObject();
        } else {
            if (String.isBlank(s.Target_Record_Id__c)) {
                throw new SuggestionException('There is no target record to update.');
            }
            record = objectType.newSObject(Id.valueOf(s.Target_Record_Id__c));
        }

        List<String> errors = new List<String>();
        for (String key : payload.keySet()) {
            if (!fieldConfig.containsKey(key)) {
                errors.add('Unexpected field "' + key + '".');
            }
        }
        for (String key : fieldConfig.keySet()) {
            Map<String, Object> cfg = (Map<String, Object>) fieldConfig.get(key);
            Schema.SObjectField field = requireField(fields, (String) cfg.get('field'));
            Object raw = payload.get(key);
            if (isBlank(raw)) {
                if (isCreate && cfg.get('required') == true) {
                    errors.add('"' + key + '" is required.');
                }
                continue;
            }
            Object value = coerce(field.getDescribe(), raw);
            if (value == null) {
                errors.add('"' + key + '" has an invalid value.');
            } else {
                record.put(field, value);
            }
        }
        if (!errors.isEmpty()) {
            throw new SuggestionException(String.join(errors, ' '));
        }

        if (isCreate) {
            String clientField = (String) config.get('clientField');
            if (String.isNotBlank(clientField) && s.Client__c != null) {
                record.put(requireField(fields, clientField), s.Client__c);
            }
            String sourceField = (String) config.get('sourceField');
            if (String.isNotBlank(sourceField) && String.isNotBlank(s.Source_Record_Id__c)) {
                record.put(requireField(fields, sourceField), Id.valueOf(s.Source_Record_Id__c));
            }
            Map<String, Object> defaults = (Map<String, Object>) config.get('defaults');
            if (defaults != null) {
                for (String apiName : defaults.keySet()) {
                    Schema.SObjectField field = requireField(fields, apiName);
                    record.put(field, coerce(field.getDescribe(), defaults.get(apiName)));
                }
            }
            String queue = (String) config.get('ownerQueue');
            if (String.isNotBlank(queue)) {
                record.put('OwnerId', queueId(queue));
            }
        }
        return record;
    }

    /**
     * For an update: the target's values now of the fields the update is about
     * to write, keyed by payload key (null for a blank field), as JSON. An
     * update replaces whole fields, so without this the text it replaced is
     * gone. Read with the user's own access; a field they can't read is left
     * out.
     */
    private static String previousValues(Suggestion_Action_Type__mdt actionType, SObject record) {
        Map<String, Object> config = parseObject(actionType.Field_Map__c, 'Field map');
        Map<String, Object> fieldConfig = (Map<String, Object>) config.get('fields');
        Map<String, String> keyByField = new Map<String, String>();
        for (String key : fieldConfig.keySet()) {
            String apiName = (String) ((Map<String, Object>) fieldConfig.get(key)).get('field');
            keyByField.put(apiName.toLowerCase(), key);
        }
        List<String> fieldNames = new List<String>();
        for (String apiName : record.getPopulatedFieldsAsMap().keySet()) {
            if (apiName != 'Id') {
                fieldNames.add(apiName); // names from the describe (buildRecord), not the registry's text
            }
        }
        if (fieldNames.isEmpty()) {
            return null;
        }
        Id targetId = record.Id;
        List<SObject> rows = Database.query('SELECT ' + String.join(fieldNames, ', ')
            + ' FROM ' + record.getSObjectType().getDescribe().getName() + ' WHERE Id = :targetId');
        rows = Security.stripInaccessible(AccessType.READABLE, rows).getRecords();
        if (rows.isEmpty()) {
            return null;
        }
        // Queried fields count as populated even when null; stripped ones don't.
        Map<String, Object> readable = rows[0].getPopulatedFieldsAsMap();
        Map<String, Object> previous = new Map<String, Object>();
        for (String apiName : fieldNames) {
            if (readable.containsKey(apiName)) {
                previous.put(keyByField.get(apiName.toLowerCase()), readable.get(apiName));
            }
        }
        return fitPrevious(previous);
    }

    /**
     * The previous values as JSON, within Previous_Values__c's length: if they
     * don't all fit, the longest are replaced by a note until they do, so a
     * very long field never stops a practitioner applying a suggestion.
     */
    @TestVisible
    private static String fitPrevious(Map<String, Object> previous) {
        Integer limitLength = Suggestion__c.Previous_Values__c.getDescribe().getLength();
        String serialized = JSON.serialize(previous);
        while (serialized.length() > limitLength) {
            String longest = null;
            Integer longestLength = -1;
            for (String key : previous.keySet()) {
                Integer len = JSON.serialize(previous.get(key)).length();
                if (len > longestLength && previous.get(key) != TOO_LONG) {
                    longest = key;
                    longestLength = len;
                }
            }
            if (longest == null) {
                return null;
            }
            previous.put(longest, TOO_LONG);
            serialized = JSON.serialize(previous);
        }
        return serialized;
    }

    @TestVisible
    private static final String TOO_LONG = '(not kept: too long)';

    private static Schema.SObjectField requireField(Map<String, Schema.SObjectField> fields, String apiName) {
        Schema.SObjectField field = String.isBlank(apiName) ? null : fields.get(apiName);
        if (field == null) {
            throw new SuggestionException('The registry refers to an unknown field: ' + apiName);
        }
        return field;
    }

    /** Converts a JSON value to the field's type. Returns null if it doesn't fit. */
    private static Object coerce(Schema.DescribeFieldResult d, Object raw) {
        String text = String.valueOf(raw).trim();
        Object result;
        try {
            switch on d.getType() {
                when BOOLEAN {
                    if (raw instanceof Boolean) {
                        result = raw;
                    } else if (text.equalsIgnoreCase('true') || text.equalsIgnoreCase('false')) {
                        result = Boolean.valueOf(text);
                    }
                }
                when DATE {
                    result = Date.valueOf(text); // expects yyyy-MM-dd
                }
                when DATETIME {
                    result = (Datetime) JSON.deserialize('"' + text + '"', Datetime.class); // ISO 8601
                }
                when INTEGER {
                    result = Integer.valueOf(text);
                }
                when DOUBLE, CURRENCY, PERCENT {
                    result = Decimal.valueOf(text);
                }
                when REFERENCE {
                    result = Id.valueOf(text);
                }
                when PICKLIST {
                    result = isActivePicklistValue(d, text) ? text : null;
                }
                when MULTIPICKLIST {
                    Boolean allValid = true;
                    for (String v : text.split(';')) {
                        allValid = allValid && isActivePicklistValue(d, v.trim());
                    }
                    result = allValid ? text : null;
                }
                when else {
                    // Text of all kinds. Reject rather than silently truncate clinical text.
                    Integer maxLength = d.getLength();
                    result = (maxLength > 0 && text.length() > maxLength) ? null : text;
                }
            }
        } catch (Exception e) {
            result = null;
        }
        return result;
    }

    private static Boolean isActivePicklistValue(Schema.DescribeFieldResult d, String value) {
        for (Schema.PicklistEntry entry : d.getPicklistValues()) {
            if (entry.isActive() && entry.getValue().equals(value)) {
                return true;
            }
        }
        return false;
    }

    private static Boolean isBlank(Object raw) {
        return raw == null || (raw instanceof String && String.isBlank((String) raw));
    }

    private static Map<String, Object> parseObject(String text, String label) {
        if (String.isBlank(text)) {
            return new Map<String, Object>();
        }
        try {
            Object parsed = JSON.deserializeUntyped(text);
            if (parsed instanceof Map<String, Object>) {
                return (Map<String, Object>) parsed;
            }
        } catch (Exception e) {
            // fall through to the error below
        }
        throw new SuggestionException(label + ' is not a valid JSON object.');
    }

    private static Id queueId(String developerName) {
        List<Group> rows = [
            SELECT Id FROM Group WHERE Type = 'Queue' AND DeveloperName = :developerName LIMIT 1
        ];
        if (rows.isEmpty()) {
            throw new SuggestionException('Queue not found: ' + developerName);
        }
        return rows[0].Id;
    }

    // ------------------------------------------------------------ bookkeeping

    /**
     * Updates to the suggestion itself run without sharing, so practitioners need
     * only read access to Suggestion__c and can't edit status or payload directly.
     * Permission to act was already checked in checkReviewable().
     */
    private without sharing class Bookkeeper {

        void markApplied(Id suggestionId, Boolean edited, String finalPayloadJson, String previousJson, Id recordId) {
            update new Suggestion__c(
                Id = suggestionId,
                Status__c = edited ? STATUS_ACCEPTED_WITH_EDITS : STATUS_ACCEPTED,
                Final_Payload__c = finalPayloadJson,
                Previous_Values__c = previousJson,
                Created_Record_Id__c = recordId,
                Reviewed_By__c = UserInfo.getUserId(),
                Reviewed_At__c = Datetime.now(),
                Error__c = null
            );
        }

        void markDismissed(Id suggestionId, String reason, String note) {
            update new Suggestion__c(
                Id = suggestionId,
                Status__c = STATUS_DISMISSED,
                Dismiss_Reason__c = reason,
                Dismiss_Note__c = note,
                Reviewed_By__c = UserInfo.getUserId(),
                Reviewed_At__c = Datetime.now()
            );
        }

        void recordError(Id suggestionId, String message) {
            // Status stays Pending, so the practitioner can fix the problem and retry.
            update new Suggestion__c(Id = suggestionId, Error__c = message.abbreviate(32000));
        }
    }
}
