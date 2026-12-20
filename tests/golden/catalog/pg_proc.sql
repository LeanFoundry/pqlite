-- system catalog pg_proc: rows below FirstUnpinnedObjectId (12000)
SELECT count(*) FROM pg_proc WHERE oid < 12000;
SELECT oid, proname, pronamespace, proowner, prolang, procost, prorows, provariadic, prosupport, prokind, prosecdef, proleakproof, proisstrict, proretset, provolatile, proparallel, pronargs, pronargdefaults, prorettype, proargtypes, proallargtypes, proargmodes, proargnames, protrftypes, prosrc, probin, prosqlbody, proconfig
FROM pg_proc WHERE oid < 12000 AND prolang = 12 AND proargdefaults IS NULL AND oid::int8 % 200 = 0 ORDER BY oid;
