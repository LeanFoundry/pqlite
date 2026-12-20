-- the functions of plpgsql are real numbers in pg_proc, and members of extension plpgsql
select proname, procost, prorows from pg_proc where proname like 'plpgsql\_%' order by 1;
select sum(procost) > 0, sum(prorows) >= 0 from pg_proc;
drop function pg_catalog.plpgsql_inline_handler(internal);
drop function pg_catalog.plpgsql_call_handler();
drop function pg_catalog.plpgsql_validator(oid);
