@IsTest
private class SuggestionPanelControllerTest {

    private static final String TYPE_KEY = 'TEST_TASK';

    private static void useTestRegistry() {
        SuggestionService.registryOverride = new Map<String, Suggestion_Action_Type__mdt>{
            TYPE_KEY => new Suggestion_Action_Type__mdt(
                Target_Object__c = 'Task',
                Operation__c = 'Create',
                Mode__c = 'Live',
                Field_Map__c = '{"fields":{'
                    + '"subject":{"field":"Subject","required":true},'
                    + '"due":{"field":"ActivityDate"}}}',
                Dismiss_Requires_Note__c = false,
                Escalate_On_Dismiss__c = false
            )
        };
    }

    private static Id makeClient() {
        RecordType personType = [
            SELECT Id FROM RecordType
            WHERE SobjectType = 'Account' AND IsPersonType = true AND IsActive = true
            LIMIT 1
        ];
        Account client = new Account(RecordTypeId = personType.Id, FirstName = 'Test', LastName = 'Client');
        insert client;
        return client.Id;
    }

    private static Suggestion__c makeSuggestion(Id clientId, String payload) {
        Suggestion__c s = new Suggestion__c(
            Status__c = SuggestionService.STATUS_PENDING,
            Action_Type__c = TYPE_KEY,
            Assigned_To__c = UserInfo.getUserId(),
            Client__c = clientId,
            Source_Object__c = 'Account',
            Source_Record_Id__c = clientId,
            Proposed_Payload__c = payload,
            Evidence_Quote__c = 'Needs an OT assessment for a shower chair.',
            Rationale__c = 'Equipment assessment needed.'
        );
        insert s;
        return s;
    }

    private static String orEmpty(String message) {
        return message == null ? '' : message;
    }

    @IsTest
    static void panelDataDescribesPendingSuggestions() {
        useTestRegistry();
        Id clientId = makeClient();
        makeSuggestion(clientId, '{"subject":"Book OT assessment","due":"2026-12-01"}');

        SuggestionPanelController.PanelData data = SuggestionPanelController.getPanelData(clientId);

        Assert.areEqual(1, data.suggestions.size());
        SuggestionPanelController.SuggestionView v = data.suggestions[0];
        Assert.isTrue(v.canReview);
        Assert.areEqual('Needs an OT assessment for a shower chair.', v.evidence);
        Assert.areEqual(2, v.fields.size());
        Assert.areEqual('subject', v.fields[0].key);
        Assert.areEqual('Book OT assessment', v.fields[0].value);
        Assert.isTrue(v.fields[0].required);
        Assert.areEqual('date', v.fields[1].type);
        Assert.isFalse(data.dismissReasons.isEmpty());
    }

    @IsTest
    static void panelShowsCurrentValuesForUpdates() {
        useTestRegistry();
        SuggestionService.registryOverride.get(TYPE_KEY).Operation__c = 'Update';
        Id clientId = makeClient();
        Task existing = new Task(Subject = 'Call GP', ActivityDate = Date.newInstance(2026, 12, 1));
        insert existing;
        Suggestion__c s = makeSuggestion(clientId, '{"subject":"Call GP about the fall"}');
        s.Target_Record_Id__c = existing.Id;
        update s;

        SuggestionPanelController.SuggestionView v = SuggestionPanelController.getPanelData(clientId).suggestions[0];

        Assert.areEqual('Update', v.operation);
        Assert.isNull(v.error, orEmpty(v.error));
        Assert.areEqual('Call GP about the fall', v.fields[0].value);
        Assert.areEqual('Call GP', v.fields[0].currentValue);
        Assert.isNull(v.fields[1].value, 'nothing proposed for the due date');
        Assert.areEqual('2026-12-01', v.fields[1].currentValue);
    }

    @IsTest
    static void panelFlagsMissingUpdateTarget() {
        useTestRegistry();
        SuggestionService.registryOverride.get(TYPE_KEY).Operation__c = 'Update';
        Id clientId = makeClient();
        Task gone = new Task(Subject = 'Call GP');
        insert gone;
        Suggestion__c s = makeSuggestion(clientId, '{"subject":"Call GP about the fall"}');
        s.Target_Record_Id__c = gone.Id;
        update s;
        delete gone;

        SuggestionPanelController.SuggestionView v = SuggestionPanelController.getPanelData(clientId).suggestions[0];

        Assert.isTrue(orEmpty(v.error).contains('not found'), orEmpty(v.error));
        Assert.isNull(v.fields[0].currentValue);
    }

    @IsTest
    static void panelHidesNonLiveTypes() {
        useTestRegistry();
        SuggestionService.registryOverride.get(TYPE_KEY).Mode__c = 'Shadow';
        Id clientId = makeClient();
        makeSuggestion(clientId, '{"subject":"Book OT assessment"}');

        Assert.areEqual(0, SuggestionPanelController.getPanelData(clientId).suggestions.size());
    }

    @IsTest
    static void applyAndDismissFromPanel() {
        useTestRegistry();
        Id clientId = makeClient();
        Suggestion__c toApply = makeSuggestion(clientId, '{"subject":"Book OT assessment"}');
        Suggestion__c toDismiss = makeSuggestion(clientId, '{"subject":"Call daughter"}');

        Test.startTest();
        SuggestionPanelController.ActionResult applied =
            SuggestionPanelController.applySuggestion(toApply.Id, '{"subject":"Book OT next week"}', false);
        SuggestionPanelController.ActionResult dismissed =
            SuggestionPanelController.dismissSuggestion(toDismiss.Id, 'Already recorded', null);
        Test.stopTest();

        Assert.areEqual('APPLIED', applied.outcome, orEmpty(applied.message));
        Assert.areEqual('Book OT next week', [SELECT Subject FROM Task WHERE Id = :applied.recordId].Subject);
        Assert.areEqual('DISMISSED', dismissed.outcome, orEmpty(dismissed.message));
        Assert.areEqual(0, SuggestionPanelController.getPanelData(clientId).suggestions.size());
    }

    @IsTest
    static void referencesShowTheRecordsName() {
        useTestRegistry();
        SuggestionService.registryOverride.get(TYPE_KEY).Field_Map__c = '{"fields":{'
            + '"subject":{"field":"Subject","required":true},'
            + '"owner":{"field":"OwnerId"}}}';
        Id clientId = makeClient();
        makeSuggestion(clientId, '{"subject":"Book OT assessment","owner":"' + UserInfo.getUserId() + '"}');

        SuggestionPanelController.FieldInput owner = SuggestionPanelController.getPanelData(clientId).suggestions[0].fields[1];

        Assert.areEqual('reference', owner.type);
        Assert.areEqual(UserInfo.getUserId(), owner.value, 'The Id is still what gets applied');
        Assert.areEqual(UserInfo.getName(), owner.displayValue);
    }

    @IsTest
    static void aReferenceThatIsNotAnIdHasNoName() {
        useTestRegistry();
        SuggestionService.registryOverride.get(TYPE_KEY).Field_Map__c = '{"fields":{'
            + '"subject":{"field":"Subject","required":true},'
            + '"owner":{"field":"OwnerId"}}}';
        Id clientId = makeClient();
        makeSuggestion(clientId, '{"subject":"Book OT assessment","owner":"not an id"}');

        SuggestionPanelController.FieldInput owner = SuggestionPanelController.getPanelData(clientId).suggestions[0].fields[1];

        Assert.isNull(owner.displayValue);
    }

    @IsTest
    static void detailShowsProposedAppliedAndPrevious() {
        useTestRegistry();
        SuggestionService.registryOverride.get(TYPE_KEY).Operation__c = 'Update';
        Id clientId = makeClient();
        Task existing = new Task(Subject = 'Call GP');
        insert existing;
        Suggestion__c s = makeSuggestion(clientId, '{"subject":"Call GP about the fall"}');
        s.Target_Record_Id__c = existing.Id;
        update s;

        SuggestionPanelController.SuggestionDetail before = SuggestionPanelController.getSuggestionDetail(s.Id);
        Assert.isFalse(before.applied);
        Assert.areEqual('Call GP about the fall', before.fields[0].value);

        SuggestionService.Result res = SuggestionService.apply(s.Id, '{"subject":"Call GP about both falls"}', false);
        Assert.areEqual(SuggestionService.Outcome.APPLIED, res.outcome, orEmpty(res.message));

        SuggestionPanelController.SuggestionDetail d = SuggestionPanelController.getSuggestionDetail(s.Id);
        Assert.isTrue(d.applied);
        Assert.isTrue(d.previousKept);
        Assert.areEqual(SuggestionService.STATUS_ACCEPTED_WITH_EDITS, d.status);
        SuggestionPanelController.FieldInput subject = d.fields[0];
        Assert.areEqual('Call GP about the fall', subject.value, 'proposed');
        Assert.areEqual('Call GP about both falls', subject.finalValue, 'applied');
        Assert.isTrue(subject.hasPrevious);
        Assert.areEqual('Call GP', subject.previousValue, 'before');
        Assert.isFalse(d.fields[1].hasPrevious, 'due was not changed');
    }

    @IsTest
    static void detailOfAShadowSuggestion() {
        useTestRegistry();
        Id clientId = makeClient();
        Suggestion__c s = makeSuggestion(clientId, '{"subject":"Book OT assessment"}');
        s.Status__c = SuggestionService.STATUS_SHADOW;
        update s;

        SuggestionPanelController.SuggestionDetail d = SuggestionPanelController.getSuggestionDetail(s.Id);

        Assert.areEqual(SuggestionService.STATUS_SHADOW, d.status);
        Assert.isFalse(d.applied);
        Assert.areEqual('Book OT assessment', d.fields[0].value);
    }
}
