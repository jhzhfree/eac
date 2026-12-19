-- Stable, streaming row digests. No business values are printed by psql.
SET LOCAL search_path = pg_catalog;
SET LOCAL timezone = 'UTC';
SET LOCAL datestyle = 'ISO, YMD';
SET LOCAL intervalstyle = 'iso_8601';
SET LOCAL extra_float_digits = 3;
SET LOCAL bytea_output = 'hex';
SET LOCAL row_security = off;
SELECT format(
  $q$COPY (SELECT 'table:' || encode(sha256(convert_to(%L,'UTF8')),'hex')
     UNION ALL SELECT encode(sha256(convert_to(row_to_json(t)::text,'UTF8')),'hex') COLLATE "C" AS d
           FROM ONLY %I.%I AS t ORDER BY 1) TO STDOUT;$q$,
  json_build_array(n.nspname,c.relname,c.relkind,
    (SELECT json_agg(json_build_array(a.attname,format_type(a.atttypid,a.atttypmod),a.attnotnull)
                     ORDER BY a.attnum)
       FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped))::text,
  n.nspname,c.relname)
FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
WHERE c.relkind IN ('r','p') AND n.nspname NOT LIKE 'pg\_%' AND n.nspname<>'information_schema'
ORDER BY n.nspname COLLATE "C", c.relname COLLATE "C"
\gexec

SELECT format(
  $q$SELECT 'sequence:' || encode(sha256(convert_to(json_build_array(%L,last_value,is_called)::text,'UTF8')),'hex')
     FROM %I.%I$q$, json_build_array(n.nspname,c.relname)::text,n.nspname,c.relname)
FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
WHERE c.relkind='S' AND n.nspname NOT LIKE 'pg\_%' AND n.nspname<>'information_schema'
ORDER BY n.nspname COLLATE "C", c.relname COLLATE "C"
\gexec
