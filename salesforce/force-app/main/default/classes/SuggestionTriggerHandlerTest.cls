@IsTest
private class SuggestionTriggerHandlerTest {

    @TestSetup
    static void makeClient() {
        RecordType personType = [
            SELECT Id FROM RecordType
            WHERE SobjectType = 'Account' AND IsPersonType = true AND IsActive = true
            LIMIT 1
        ];
        insert new Account(RecordTypeId = personType.Id, FirstName = 'Test', LastName = 'Client');
    }

    private static Suggestion__c insertWithStatus(String status) {
        Suggestion__c s = new Suggestion__c(
            Client__c = [SELECT Id FROM Account LIMIT 1].Id,
            Status__c = status,
            Action_Type__c = 'CREATE_RISK',
            Source_Object__c = 'Account',
            Evidence_Quote__c = 'She fell in the bathroom.'
        );
        insert s;
        return s;
    }

    private static Database.SaveResult supersede(Suggestion__c s) {
        return Database.update(
            new Suggestion__c(Id = s.Id, Status__c = SuggestionService.STATUS_SUPERSEDED), false);
    }

    private static String statusOf(Suggestion__c s) {
        return [SELECT Status__c FROM Suggestion__c WHERE Id = :s.Id].Status__c;
    }

    @IsTest
    static void pendingAndShadowCanBeSuperseded() {
        for (String status : new List<String>{ SuggestionService.STATUS_PENDING, SuggestionService.STATUS_SHADOW }) {
            Suggestion__c s = insertWithStatus(status);
            Database.SaveResult r = supersede(s);
            Assert.isTrue(r.isSuccess(), 'Supersede from ' + status + ' should succeed');
            Assert.areEqual(SuggestionService.STATUS_SUPERSEDED, statusOf(s), 'Status after supersede from ' + status);
        }
    }

    @IsTest
    static void reviewedSuggestionsCannotBeSuperseded() {
        List<String> reviewed = new List<String>{
            SuggestionService.STATUS_ACCEPTED,
            SuggestionService.STATUS_ACCEPTED_WITH_EDITS,
            SuggestionService.STATUS_DISMISSED,
            'Expired'
        };
        for (String status : reviewed) {
            Suggestion__c s = insertWithStatus(status);
            Database.SaveResult r = supersede(s);
            Assert.isFalse(r.isSuccess(), 'Supersede from ' + status + ' should be rejected');
            Assert.areEqual(StatusCode.FIELD_CUSTOM_VALIDATION_EXCEPTION, r.getErrors()[0].getStatusCode(),
                'Error code for ' + status);
            Assert.areEqual(status, statusOf(s), 'Status should be unchanged for ' + status);
        }
    }

    @IsTest
    static void bulkUpdateRejectsOnlyTheReviewedOnes() {
        Suggestion__c pending = insertWithStatus(SuggestionService.STATUS_PENDING);
        Suggestion__c dismissed = insertWithStatus(SuggestionService.STATUS_DISMISSED);
        List<Database.SaveResult> results = Database.update(new List<Suggestion__c>{
            new Suggestion__c(Id = pending.Id, Status__c = SuggestionService.STATUS_SUPERSEDED),
            new Suggestion__c(Id = dismissed.Id, Status__c = SuggestionService.STATUS_SUPERSEDED)
        }, false);
        Assert.isTrue(results[0].isSuccess(), 'Pending one should be superseded');
        Assert.isFalse(results[1].isSuccess(), 'Dismissed one should be rejected');
    }

    @IsTest
    static void otherUpdatesAreUnaffected() {
        Suggestion__c superseded = insertWithStatus(SuggestionService.STATUS_SUPERSEDED);
        superseded.Error__c = 'note';
        update superseded; // already Superseded: not a transition, so allowed

        Suggestion__c accepted = insertWithStatus(SuggestionService.STATUS_ACCEPTED);
        accepted.Error__c = 'note';
        update accepted;
        Assert.areEqual(SuggestionService.STATUS_ACCEPTED, statusOf(accepted), 'Unrelated edit keeps status');
    }
}
