SELECT format('Hello %s', 'World');
SELECT format('%s %s', 'a', NULL), format('%L', NULL), format('%L', 'O''Reilly'), format('%I', 'Mixed Case'), format('%I', 'plain');
SELECT format('%1$s %1$s %2$s', 'a', 'b'), format('%-5s|%5s|', 'ab', 'cd'), format('%%'), format('%*s|', 4, 'x');
SELECT format('SELECT ($1).%I, ($1).%I', 'instance_id', 'resource_owner');
SELECT format('%s', 1), format('%s', ARRAY[1,2]), format('%s', true), format('%L', 12.5), format(NULL);
SELECT format('%s');
SELECT format('%z', 1);
SELECT format('%I', NULL);
SELECT format('%1$s %s', 'a');
