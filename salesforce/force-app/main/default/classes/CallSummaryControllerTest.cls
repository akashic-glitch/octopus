@IsTest
private class CallSummaryControllerTest {

    private static Id makeTask() {
        Task t = new Task(Subject = 'Call', Status = 'Completed', OwnerId = UserInfo.getUserId());
        insert t;
        return t.Id;
    }

    private static Dialpad__Call_Log__c makeLog(String linkedTaskId, String summary, Datetime summarisedAt, Datetime timeOfCall) {
        return new Dialpad__Call_Log__c(
            Dialpad__Linked_Task_ID__c = linkedTaskId,
            Dialpad__Time_of_Call__c = timeOfCall,
            Call_Summary__c = summary,
            Call_Classification__c = 'Clinical',
            Call_Relevant__c = summary != null && summary.startsWith('Later'),
            Call_Summarised_At__c = summarisedAt
        );
    }

    /** Runs as the current user with Call_Summary_Read, as staff would. */
    private static List<CallSummaryController.CallSummary> fetchAsStaff(Id taskId) {
        User me = new User(Id = UserInfo.getUserId());
        System.runAs(me) {
            PermissionSet ps = [SELECT Id FROM PermissionSet WHERE Name = 'Call_Summary_Read'];
            if ([SELECT COUNT() FROM PermissionSetAssignment WHERE AssigneeId = :me.Id AND PermissionSetId = :ps.Id] == 0) {
                insert new PermissionSetAssignment(AssigneeId = me.Id, PermissionSetId = ps.Id);
            }
        }
        List<CallSummaryController.CallSummary> got;
        System.runAs(me) {
            Test.startTest();
            got = CallSummaryController.getSummaries(taskId);
            Test.stopTest();
        }
        return got;
    }

    @IsTest
    static void showsTheTasksSummariesNewestFirst() {
        Id taskId = makeTask();
        Id otherTask = makeTask();
        Datetime now = Datetime.now();
        insert new List<Dialpad__Call_Log__c>{
            makeLog(String.valueOf(taskId), 'Earlier call.', now, now.addHours(-2)),
            makeLog(String.valueOf(taskId).left(15), 'Later call, 15-character link.', now, now.addHours(-1)),
            makeLog(String.valueOf(taskId), 'Not summarised yet.', null, now),
            makeLog(String.valueOf(otherTask), 'Another task.', now, now)
        };

        List<CallSummaryController.CallSummary> got = fetchAsStaff(taskId);

        Assert.areEqual(2, got.size(), 'only this Task\'s summarised logs');
        Assert.areEqual('Later call, 15-character link.', got[0].summary, 'newest call first');
        Assert.areEqual('Earlier call.', got[1].summary, 'older call second');
        Assert.areEqual('Clinical', got[0].classification, 'classification label');
        Assert.isTrue(got[0].relevant, 'relevant flag');
        Assert.isFalse(got[1].relevant, 'not relevant flag');
        Assert.isNotNull(got[0].summarisedAt, 'summarised at');
    }

    @IsTest
    static void aTaskWithNoCallLogShowsNothing() {
        Id taskId = makeTask();
        Assert.areEqual(0, fetchAsStaff(taskId).size(), 'no call log');
        Assert.areEqual(0, CallSummaryController.getSummaries(null).size(), 'no Task');
    }

    @IsTest
    static void aFifteenCharacterLinkMustMatchCase() {
        Id taskId = makeTask();
        String id15 = String.valueOf(taskId).left(15);
        // The same Id with its letters' case swapped: SOQL matches it, the
        // exact check mustn't.
        String swapped = '';
        for (Integer i = 0; i < id15.length(); i++) {
            String c = id15.substring(i, i + 1);
            swapped += c.isAllUpperCase() ? c.toLowerCase() : c.toUpperCase();
        }
        if (swapped.equals(id15)) {
            return; // all digits: nothing to swap
        }
        Datetime now = Datetime.now();
        insert makeLog(swapped, 'A different Task.', now, now);
        Assert.areEqual(0, fetchAsStaff(taskId).size(), 'case-insensitive match not shown');
    }
}
