/**
 * "Apply suggestion" action for Flow, Lightning and the mobile app.
 *
 * Mobile app (practitioner's own OAuth token):
 *   POST /services/data/v64.0/actions/custom/apex/SuggestionApplyAction
 *   { "inputs": [ { "suggestionId": "a0X...", "editsJson": "{\"severity\":\"High\"}", "confirmStale": false } ] }
 *
 * outcome is one of APPLIED, STALE, INVALID, ALREADY_HANDLED, NOT_ALLOWED, ERROR.
 * On STALE, show the message and call again with confirmStale = true if the user agrees.
 */
public with sharing class SuggestionApplyAction {

    public class Request {
        @InvocableVariable(label='Suggestion Id' required=true)
        public Id suggestionId;

        @InvocableVariable(label='Edits (JSON object of changed values)')
        public String editsJson;

        @InvocableVariable(label='Apply even though the source has changed')
        public Boolean confirmStale;
    }

    public class Response {
        @InvocableVariable(label='Outcome')
        public String outcome;

        @InvocableVariable(label='Message')
        public String message;

        @InvocableVariable(label='Created or updated record Id')
        public Id recordId;
    }

    @InvocableMethod(label='Apply suggestion' category='Octopus'
        description='Creates or updates the record an Octopus suggestion proposes, as the current user.')
    public static List<Response> run(List<Request> requests) {
        // Called one suggestion at a time from the UI. Each apply uses a few queries,
        // so keep batches under about 20 to stay within governor limits.
        List<Response> responses = new List<Response>();
        for (Request req : requests) {
            SuggestionService.Result result =
                SuggestionService.apply(req.suggestionId, req.editsJson, req.confirmStale == true);
            Response res = new Response();
            res.outcome = result.outcome.name();
            res.message = result.message;
            res.recordId = result.recordId;
            responses.add(res);
        }
        return responses;
    }
}
