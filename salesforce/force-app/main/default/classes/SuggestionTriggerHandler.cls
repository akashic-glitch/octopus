/**
 * Guards on Suggestion__c updates.
 *
 * guardSupersede: Octopus marks a suggestion Superseded when a newer version of
 * its note proposes the same thing. It reads the suggestion, then updates it, so
 * a practitioner can accept or dismiss it in between. Without this guard,
 * Octopus's update would overwrite that review. Only Pending and Shadow
 * suggestions can become Superseded.
 *
 * The check runs against the committed row: SuggestionService.apply locks the
 * suggestion FOR UPDATE, so a concurrent supersede waits for the review to
 * commit and then sees the reviewed status here. The rejected record fails on
 * its own (Octopus writes with allOrNone=false); on its next cycle Octopus
 * re-reads the suggestions and no longer tries to supersede it.
 *
 * stampVerdict: an admin sampling suggestions sets Verdict__c; this records who
 * and when, and clears both when the verdict is cleared. It doesn't touch
 * Status__c: a verdict is a judgement for reporting, not a review.
 */
public with sharing class SuggestionTriggerHandler {

    @TestVisible
    private static final Set<String> SUPERSEDABLE = new Set<String>{
        SuggestionService.STATUS_PENDING,
        SuggestionService.STATUS_SHADOW
    };

    public static void guardSupersede(List<Suggestion__c> records, Map<Id, Suggestion__c> oldMap) {
        for (Suggestion__c s : records) {
            Suggestion__c old = oldMap.get(s.Id);
            Boolean becomingSuperseded = s.Status__c == SuggestionService.STATUS_SUPERSEDED
                && old.Status__c != SuggestionService.STATUS_SUPERSEDED;
            if (becomingSuperseded && !SUPERSEDABLE.contains(old.Status__c)) {
                s.Status__c.addError('This suggestion is already ' + old.Status__c
                    + ', so it cannot be superseded.');
            }
        }
    }

    public static void stampVerdict(List<Suggestion__c> records, Map<Id, Suggestion__c> oldMap) {
        for (Suggestion__c s : records) {
            if (s.Verdict__c == oldMap.get(s.Id).Verdict__c) {
                continue;
            }
            Boolean cleared = String.isBlank(s.Verdict__c);
            s.Verdict_By__c = cleared ? null : UserInfo.getUserId();
            s.Verdict_At__c = cleared ? null : System.now();
        }
    }
}
