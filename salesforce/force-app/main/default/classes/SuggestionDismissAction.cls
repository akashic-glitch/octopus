/**
 * "Dismiss suggestion" action for Flow, Lightning and the mobile app.
 *
 * Mobile app (practitioner's own OAuth token):
 *   POST /services/data/v64.0/actions/custom/apex/SuggestionDismissAction
 *   { "inputs": [ { "suggestionId": "a0X...", "reason": "Already recorded", "note": "Risk added last week" } ] }
 *
 * outcome is one of DISMISSED, INVALID, ALREADY_HANDLED, NOT_ALLOWED.
 */
public with sharing class SuggestionDismissAction {

    public class Request {
        @InvocableVariable(label='Suggestion Id' required=true)
        public Id suggestionId;

        @InvocableVariable(label='Reason' required=true)
        public String reason;

        @InvocableVariable(label='Note')
        public String note;
    }

    public class Response {
        @InvocableVariable(label='Outcome')
        public String outcome;

        @InvocableVariable(label='Message')
        public String message;
    }

    @InvocableMethod(label='Dismiss suggestion' category='Octopus'
        description='Dismisses an Octopus suggestion, recording the reason and the reviewer.')
    public static List<Response> run(List<Request> requests) {
        List<Response> responses = new List<Response>();
        for (Request req : requests) {
            SuggestionService.Result result =
                SuggestionService.dismiss(req.suggestionId, req.reason, req.note);
            Response res = new Response();
            res.outcome = result.outcome.name();
            res.message = result.message;
            responses.add(res);
        }
        return responses;
    }
}
