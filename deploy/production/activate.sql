-- Run only after independent validation of identity, configuration, receipts and revocation evidence.
BEGIN;
LOCK TABLE calls,eac_guard IN SHARE ROW EXCLUSIVE MODE;
DO $$
BEGIN
 IF to_regnamespace('eac_restore_pending') IS NOT NULL THEN
  RAISE EXCEPTION 'incomplete paired restore';
 END IF;
 IF EXISTS (SELECT FROM calls WHERE status IN ('RUNNING','LEASED','DISPATCHING','UNKNOWN')) THEN
  RAISE EXCEPTION 'unresolved invocations';
 END IF;
 IF NOT EXISTS (SELECT FROM eac_guard WHERE id=1 AND NOT ready AND schema_version=1) THEN
  RAISE EXCEPTION 'invalid activation state';
 END IF;
END $$;
UPDATE eac_guard SET ready=true,epoch=gen_random_uuid()::text;
INSERT INTO events(actor,action,target,detail) VALUES(current_user,'recovery.open','control','{}');
COMMIT;
