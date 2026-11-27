trigger SuggestionTrigger on Suggestion__c (before update) {
    SuggestionTriggerHandler.guardSupersede(Trigger.new, Trigger.oldMap);
}
