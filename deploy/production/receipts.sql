-- Load verified receipts from a trusted read-only business export in this session.
-- Expected temp table: evidence(request_id text, account text, ticket_id bigint,
--                              project text, requester text, PRIMARY KEY(request_id,account)).
BEGIN;
LOCK TABLE calls,eac_guard IN SHARE ROW EXCLUSIVE MODE;
DO $$ BEGIN
 IF NOT EXISTS(SELECT FROM eac_guard WHERE id=1 AND NOT ready) THEN
  RAISE EXCEPTION 'live system';
 END IF;
END $$;
WITH matching AS (
 SELECT c.id,e.ticket_id,e.account
 FROM calls c CROSS JOIN control s
 JOIN evidence e ON true
 WHERE c.id=e.request_id AND c.status='UNKNOWN' AND e.ticket_id>0
 AND e.account=s.data->'Grants'->c.grant_id->>'Account'
 AND e.requester=coalesce(nullif(s.data->'Grants'->c.grant_id->>'Delegate',''),c.instance)
 AND s.data->'Releases'->c.revision->>'Operation' IN ('create','submit')
 AND e.project=current_setting('eac.verified_project')
 AND e.account=current_setting('eac.verified_account')
), changed AS (
 UPDATE calls c SET receipt=m.ticket_id,status='SUCCESS' FROM matching m
 WHERE c.id=m.id AND c.status='UNKNOWN' RETURNING c.id,c.receipt,m.account
) INSERT INTO events(actor,action,target,detail)
 SELECT current_user,'restore.receipt',id,jsonb_build_object('account',account,'ticketId',receipt,'status','SUCCESS') FROM changed;
COMMIT;
