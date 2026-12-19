-- Quarantine a restored database. Never reopen a snapshot on its original sessions.
BEGIN;
LOCK TABLE control,calls,eac_connection,eac_rotation,eac_delivery,eac_guard IN ACCESS EXCLUSIVE MODE;
DELETE FROM eac_rotation;
-- Restored delivery rows may already have been sent. Require manual review.
UPDATE eac_delivery SET receipt_version=receipt_version+1,owner='' WHERE sent IS NOT NULL;
UPDATE eac_delivery SET receipt_version=receipt_version+1,generation=generation+1,attempts=6,owner='',due=clock_timestamp(),
 receipt_state=CASE WHEN receipt_state IN ('','held') THEN receipt_state ELSE 'checking' END,
 receipt_due=CASE WHEN receipt_state NOT IN ('','held') THEN clock_timestamp() END WHERE sent IS NULL;
UPDATE eac_guard SET ready=false,epoch=gen_random_uuid()::text;
-- The snapshot may predate revocations. Suspend all restored machines, including JWT bindings.
UPDATE control SET data=(data - 'reviewPending') || jsonb_build_object(
 'Version',coalesce((data->>'Version')::integer,0)+1,
 'Blocked',data->'Blocked' || coalesce((SELECT jsonb_object_agg('device/'||key,true)
 FROM jsonb_each(data->'Devices')),'{}'::jsonb),
 'Devices',coalesce((SELECT jsonb_object_agg(key,value||'{"Credential":{},"Client":"","Subject":""}'::jsonb)
 FROM jsonb_each(data->'Devices')),'{}'::jsonb),
 'Grants',coalesce((SELECT jsonb_object_agg(key,value||'{"Status":"revoked"}'::jsonb)
 FROM jsonb_each(data->'Grants')),'{}'::jsonb),
 'Active','{}'::jsonb,'canaries','{}'::jsonb,'PolicyID','');
UPDATE eac_connection SET generation=generation+1,token=NULL,status='REAUTHORIZE',changed=now();
WITH paused AS (
 UPDATE calls SET status=CASE WHEN status IN ('RUNNING','DISPATCHING') THEN 'UNKNOWN' ELSE 'CANCELLED' END,
 fence=fence+1 WHERE status IN ('RUNNING','DISPATCHING','LEASED','QUEUED','PENDING_APPROVAL')
 RETURNING id,status,revision,tool
) INSERT INTO events(actor,action,target,detail)
 SELECT current_user,'restore.quarantine',id,jsonb_build_object('status',status,'revision',revision,'key',tool) FROM paused;
INSERT INTO events(actor,action,target,detail) VALUES(current_user,'restore.locked','control','{}');
COMMIT;
