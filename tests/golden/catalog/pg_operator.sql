-- system catalog pg_operator: rows below FirstUnpinnedObjectId (12000)
SELECT count(*) FROM pg_operator WHERE oid < 12000;
SELECT oid, oprname, oprnamespace, oprowner, oprkind, oprcanmerge, oprcanhash, oprleft, oprright, oprresult, oprcom, oprnegate, oprcode, oprrest, oprjoin
FROM pg_operator WHERE oid < 12000 AND oid::int8 % 48 = 0 ORDER BY oid;
