-- Run as database owner after eac migrate. Attach LOGIN identities outside source control.
BEGIN;
DO $$
BEGIN
 IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='eac_runtime') THEN
  CREATE ROLE eac_runtime NOLOGIN;
 END IF;
 IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='eac_lease_runtime') THEN
  CREATE ROLE eac_lease_runtime NOLOGIN;
 END IF;
 IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='eac_archive') THEN
  CREATE ROLE eac_archive NOLOGIN;
 END IF;
END $$;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
REVOKE ALL ON public.events,public.eac_guard FROM PUBLIC,eac_runtime,eac_archive;
REVOKE ALL ON SEQUENCE public.events_seq_seq FROM PUBLIC,eac_runtime,eac_archive;
GRANT USAGE ON SCHEMA public TO eac_runtime,eac_archive,eac_lease_runtime;
GRANT SELECT ON public.events TO eac_archive,eac_runtime;
GRANT SELECT ON public.eac_guard TO eac_runtime;
GRANT INSERT(actor,action,target,detail) ON public.events TO eac_runtime;
GRANT USAGE ON SEQUENCE public.events_seq_seq TO eac_runtime;
GRANT SELECT,INSERT,UPDATE ON public.eac_delivery,public.eac_lease_health TO eac_runtime;
GRANT SELECT,INSERT,UPDATE ON public.eac_lease_health TO eac_lease_runtime;
GRANT SELECT,INSERT,UPDATE,DELETE ON public.eac_lease TO eac_runtime,eac_lease_runtime;
GRANT SELECT,INSERT ON public.eac_notice,public.eac_notice_read TO eac_runtime;
GRANT SELECT,UPDATE(data) ON public.control TO eac_runtime;
GRANT SELECT,INSERT,UPDATE ON public.calls,public.eac_connection,public.eac_rotation TO eac_runtime;
CREATE TABLE IF NOT EXISTS public.eac_legal_hold(
 seq bigint PRIMARY KEY REFERENCES public.events(seq),
 case_ref text NOT NULL CHECK(length(case_ref)>0)
);
REVOKE ALL ON public.eac_legal_hold FROM PUBLIC,eac_runtime,eac_archive;
COMMIT;
