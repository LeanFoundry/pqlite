-- system catalog pg_namespace: rows below FirstUnpinnedObjectId (12000)
SELECT count(*) FROM pg_namespace WHERE oid < 12000;
SELECT oid, nspname, nspowner FROM pg_namespace WHERE oid < 12000 ORDER BY oid;
