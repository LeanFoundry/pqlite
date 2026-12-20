-- system catalog pg_cast: rows below FirstUnpinnedObjectId (12000)
SELECT count(*) FROM pg_cast WHERE oid < 12000;
SELECT oid, castsource, casttarget, castfunc, castcontext, castmethod
FROM pg_cast WHERE oid < 12000 AND oid::int8 % 16 = 0 ORDER BY oid;
