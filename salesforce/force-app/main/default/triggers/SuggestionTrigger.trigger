trigger SuggestionTrigger on Suggestion__c (before update) {
    SuggestionTriggerHandler.guardSupersede(Trigger.new, Trigger.oldMap);
    SuggestionTriggerHandler.stampVerdict(Trigger.new, Trigger.oldMap);
}
