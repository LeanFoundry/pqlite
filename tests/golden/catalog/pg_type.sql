-- system catalog pg_type: rows below FirstUnpinnedObjectId (12000)
SELECT count(*) FROM pg_type WHERE oid < 12000;
SELECT oid, typname, typnamespace, typowner, typlen, typbyval, typtype, typcategory, typispreferred, typisdefined, typdelim, typrelid, typsubscript, typelem, typarray, typinput, typoutput, typreceive, typsend, typmodin, typmodout, typanalyze, typalign, typstorage, typnotnull, typbasetype, typtypmod, typndims, typcollation, typdefaultbin, typdefault
FROM pg_type WHERE oid < 12000 AND oid::int8 % 16 = 0 ORDER BY oid;
