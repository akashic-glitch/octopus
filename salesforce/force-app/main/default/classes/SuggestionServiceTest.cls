/**
 * Tests use Task as the target object and Account as the source record, because
 * both exist in every org. Swap in your own objects once the real registry exists.
 */
@IsTest
private class SuggestionServiceTest {

    private static final String TYPE_KEY = 'TEST_TASK';

    private static void useTestRegistry(Boolean noteRequired) {
        SuggestionService.registryOverride = new Map<String, Suggestion_Action_Type__mdt>{
            TYPE_KEY => new Suggestion_Action_Type__mdt(
                Target_Object__c = 'Task',
                Operation__c = 'Create',
                Mode__c = 'Live',
                Field_Map__c = '{"fields":{'
                    + '"subject":{"field":"Subject","required":true},'
                    + '"due":{"field":"ActivityDate"}}}',
                Dismiss_Requires_Note__c = noteRequired,
                Escalate_On_Dismiss__c = false
            )
        };
    }

    private static Suggestion__c makeSuggestion(String payload) {
        Account source = new Account(Name = 'Source record');
        insert source;
        source = [SELECT Id, LastModifiedDate FROM Account WHERE Id = :source.Id];

        Suggestion__c s = new Suggestion__c(
            Status__c = SuggestionService.STATUS_PENDING,
            Action_Type__c = TYPE_KEY,
            Assigned_To__c = UserInfo.getUserId(),
            Source_Object__c = 'Account',
            Source_Record_Id__c = source.Id,
            Source_Version__c = source.LastModifiedDate,
            Proposed_Payload__c = payload,
            Evidence_Quote__c = 'Needs an OT assessment for a shower chair.',
            Client__c = makeClient()
        );
        insert s;
        return s;
    }

    /**
     * Creates a person account to act as the client. Add any fields your own
     * validation rules require (e.g. date of birth) to the new Account below.
     */
    private static Id makeClient() {
        RecordType personType = [
            SELECT Id FROM RecordType
            WHERE SobjectType = 'Account' AND IsPersonType = true AND IsActive = true
            LIMIT 1
        ];
        Account client = new Account(
            RecordTypeId = personType.Id,
            FirstName = 'Test',
            LastName = 'Client'
        );
        insert client;
        return client.Id;
    }

    // Assert methods reject a null message, and success results carry none.
    private static String orEmpty(String message) {
        return message == null ? '' : message;
    }

    private static Suggestion__c reload(Id suggestionId) {
        return [
            SELECT Status__c, Created_Record_Id__c, Final_Payload__c, Reviewed_By__c,
                   Reviewed_At__c, Dismiss_Reason__c, Dismiss_Note__c, Error__c
            FROM Suggestion__c WHERE Id = :suggestionId
        ];
    }

    @IsTest
    static void applyCreatesTargetRecordAndMarksAccepted() {
        useTestRegistry(true);
        Suggestion__c s = makeSuggestion('{"subject":"Book OT assessment","due":"2026-12-01"}');

        Test.startTest();
        SuggestionService.Result res = SuggestionService.apply(s.Id, null, false);
        Test.stopTest();

        Assert.areEqual(SuggestionService.Outcome.APPLIED, res.outcome, orEmpty(res.message));
        Task created = [SELECT Subject, ActivityDate FROM Task WHERE Id = :res.recordId];
        Assert.areEqual('Book OT assessment', created.Subject);
        Assert.areEqual(Date.newInstance(2026, 12, 1), created.ActivityDate);

        Suggestion__c after = reload(s.Id);
        Assert.areEqual(SuggestionService.STATUS_ACCEPTED, after.Status__c);
        Assert.areEqual(String.valueOf(res.recordId), after.Created_Record_Id__c);
        Assert.areEqual(UserInfo.getUserId(), after.Reviewed_By__c);
        Assert.isNotNull(after.Reviewed_At__c);
    }

    @IsTest
    static void applyWithEditsMarksAcceptedWithEdits() {
        useTestRegistry(true);
        Suggestion__c s = makeSuggestion('{"subject":"Book OT assessment","due":"2026-12-01"}');

        SuggestionService.Result res =
            SuggestionService.apply(s.Id, '{"subject":"Book OT assessment next week"}', false);

        Assert.areEqual(SuggestionService.Outcome.APPLIED, res.outcome, orEmpty(res.message));
        Assert.areEqual('Book OT assessment next week',
            [SELECT Subject FROM Task WHERE Id = :res.recordId].Subject);
        Suggestion__c after = reload(s.Id);
        Assert.areEqual(SuggestionService.STATUS_ACCEPTED_WITH_EDITS, after.Status__c);
        Assert.isTrue(after.Final_Payload__c.contains('next week'));
    }

    @IsTest
    static void applyTwiceReturnsAlreadyHandled() {
        useTestRegistry(true);
        Suggestion__c s = makeSuggestion('{"subject":"Book OT assessment"}');

        SuggestionService.apply(s.Id, null, false);
        SuggestionService.Result second = SuggestionService.apply(s.Id, null, false);

        Assert.areEqual(SuggestionService.Outcome.ALREADY_HANDLED, second.outcome);
        Assert.areEqual(1, [SELECT COUNT() FROM Task]);
    }

    @IsTest
    static void applyAfterSourceChangedNeedsConfirmation() {
        useTestRegistry(true);
        Suggestion__c s = makeSuggestion('{"subject":"Book OT assessment"}');
        s.Source_Version__c = Datetime.now().addMinutes(-10);
        update s;

        SuggestionService.Result first = SuggestionService.apply(s.Id, null, false);
        Assert.areEqual(SuggestionService.Outcome.STALE, first.outcome);
        Assert.areEqual(SuggestionService.STATUS_PENDING, reload(s.Id).Status__c);

        SuggestionService.Result confirmed = SuggestionService.apply(s.Id, null, true);
        Assert.areEqual(SuggestionService.Outcome.APPLIED, confirmed.outcome, orEmpty(confirmed.message));
    }

    @IsTest
    static void applyMissingRequiredFieldIsInvalid() {
        useTestRegistry(true);
        Suggestion__c s = makeSuggestion('{"due":"2026-12-01"}');

        SuggestionService.Result res = SuggestionService.apply(s.Id, null, false);

        Assert.areEqual(SuggestionService.Outcome.INVALID, res.outcome);
        Assert.isTrue(res.message.contains('subject'));
        Assert.areEqual(SuggestionService.STATUS_PENDING, reload(s.Id).Status__c);
        Assert.areEqual(0, [SELECT COUNT() FROM Task]);
    }

    @IsTest
    static void applyUnexpectedFieldIsInvalid() {
        useTestRegistry(true);
        Suggestion__c s = makeSuggestion('{"subject":"Book OT assessment","ownerId":"005000000000000"}');

        SuggestionService.Result res = SuggestionService.apply(s.Id, null, false);

        Assert.areEqual(SuggestionService.Outcome.INVALID, res.outcome);
        Assert.isTrue(res.message.contains('ownerId'));
    }

    @IsTest
    static void applyUnknownTypeIsInvalid() {
        SuggestionService.registryOverride = new Map<String, Suggestion_Action_Type__mdt>();
        Suggestion__c s = makeSuggestion('{"subject":"Book OT assessment"}');

        SuggestionService.Result res = SuggestionService.apply(s.Id, null, false);

        Assert.areEqual(SuggestionService.Outcome.INVALID, res.outcome);
    }

    @IsTest
    static void dismissRequiresNoteWhenFlagged() {
        useTestRegistry(true);
        Suggestion__c s = makeSuggestion('{"subject":"Book OT assessment"}');

        SuggestionService.Result withoutNote = SuggestionService.dismiss(s.Id, 'Not relevant', null);
        Assert.areEqual(SuggestionService.Outcome.INVALID, withoutNote.outcome);

        SuggestionService.Result withNote =
            SuggestionService.dismiss(s.Id, 'Not relevant', 'Client already has a shower chair.');
        Assert.areEqual(SuggestionService.Outcome.DISMISSED, withNote.outcome, orEmpty(withNote.message));

        Suggestion__c after = reload(s.Id);
        Assert.areEqual(SuggestionService.STATUS_DISMISSED, after.Status__c);
        Assert.areEqual('Not relevant', after.Dismiss_Reason__c);
        Assert.areEqual(UserInfo.getUserId(), after.Reviewed_By__c);
    }

    @IsTest
    static void dismissWithoutNoteWhenNotFlagged() {
        useTestRegistry(false);
        Suggestion__c s = makeSuggestion('{"subject":"Book OT assessment"}');

        SuggestionService.Result res = SuggestionService.dismiss(s.Id, 'Already recorded', null);

        Assert.areEqual(SuggestionService.Outcome.DISMISSED, res.outcome, orEmpty(res.message));
    }

    @IsTest
    static void dismissRejectsUnknownReason() {
        useTestRegistry(false);
        Suggestion__c s = makeSuggestion('{"subject":"Book OT assessment"}');

        SuggestionService.Result res = SuggestionService.dismiss(s.Id, 'Not a real reason', 'note');

        Assert.areEqual(SuggestionService.Outcome.INVALID, res.outcome);
    }

    @IsTest
    static void invocableActionsReturnOutcomes() {
        useTestRegistry(false);
        Suggestion__c toApply = makeSuggestion('{"subject":"Book OT assessment"}');
        Suggestion__c toDismiss = makeSuggestion('{"subject":"Call daughter"}');

        SuggestionApplyAction.Request applyReq = new SuggestionApplyAction.Request();
        applyReq.suggestionId = toApply.Id;
        SuggestionDismissAction.Request dismissReq = new SuggestionDismissAction.Request();
        dismissReq.suggestionId = toDismiss.Id;
        dismissReq.reason = 'Already recorded';

        Test.startTest();
        List<SuggestionApplyAction.Response> applied =
            SuggestionApplyAction.run(new List<SuggestionApplyAction.Request>{ applyReq });
        List<SuggestionDismissAction.Response> dismissed =
            SuggestionDismissAction.run(new List<SuggestionDismissAction.Request>{ dismissReq });
        Test.stopTest();

        Assert.areEqual('APPLIED', applied[0].outcome, orEmpty(applied[0].message));
        Assert.isNotNull(applied[0].recordId);
        Assert.areEqual('DISMISSED', dismissed[0].outcome, orEmpty(dismissed[0].message));
    }

    @IsTest
    static void applyingAnUpdateKeepsTheValuesItReplaced() {
        useTestRegistry(false);
        SuggestionService.registryOverride.get(TYPE_KEY).Operation__c = 'Update';
        Task existing = new Task(Subject = 'Call GP');
        insert existing;
        Suggestion__c s = makeSuggestion('{"subject":"Call GP about the fall","due":"2026-12-01"}');
        s.Target_Record_Id__c = existing.Id;
        update s;

        SuggestionService.Result res = SuggestionService.apply(s.Id, null, false);

        Assert.areEqual(SuggestionService.Outcome.APPLIED, res.outcome, orEmpty(res.message));
        Map<String, Object> previous = (Map<String, Object>) JSON.deserializeUntyped(
            [SELECT Previous_Values__c FROM Suggestion__c WHERE Id = :s.Id].Previous_Values__c);
        Assert.areEqual('Call GP', previous.get('subject'));
        Assert.isTrue(previous.containsKey('due'), 'A blank field is kept as blank');
        Assert.isNull(previous.get('due'));
        Assert.areEqual('Call GP about the fall', [SELECT Subject FROM Task WHERE Id = :existing.Id].Subject);
    }

    @IsTest
    static void applyingACreateKeepsNoPreviousValues() {
        useTestRegistry(false);
        Suggestion__c s = makeSuggestion('{"subject":"Book OT assessment"}');
        SuggestionService.apply(s.Id, null, false);
        Assert.isNull([SELECT Previous_Values__c FROM Suggestion__c WHERE Id = :s.Id].Previous_Values__c);
    }

    @IsTest
    static void previousValuesTooLongDropTheLongestFirst() {
        Integer limitLength = Suggestion__c.Previous_Values__c.getDescribe().getLength();
        Map<String, Object> previous = new Map<String, Object>{
            'long' => 'x'.repeat(limitLength),
            'short' => 'kept'
        };
        Map<String, Object> got = (Map<String, Object>) JSON.deserializeUntyped(SuggestionService.fitPrevious(previous));
        Assert.areEqual(SuggestionService.TOO_LONG, got.get('long'));
        Assert.areEqual('kept', got.get('short'));
    }
}
