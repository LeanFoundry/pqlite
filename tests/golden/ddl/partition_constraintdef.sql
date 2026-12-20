-- pg_get_partition_constraintdef of list, range, default and sub-partitioned partitions
create table pcd_l (a int, b text) partition by list (a);
create table pcd_l1 partition of pcd_l for values in (1, 2);
create table pcd_l2 partition of pcd_l for values in (3, null);
create table pcd_l4 partition of pcd_l default;
create table pcd_r (a int, b int) partition by range (a, b);
create table pcd_r1 partition of pcd_r for values from (1, 1) to (1, 10);
create table pcd_r2 partition of pcd_r for values from (1, 10) to (2, minvalue);
create table pcd_r4 partition of pcd_r default;
create table pcd_s (a int, b text) partition by list (a);
create table pcd_s1 partition of pcd_s for values in (1) partition by list (b);
create table pcd_s1a partition of pcd_s1 for values in ('x');
create table pcd_s1b partition of pcd_s1 default;
create table pcd_s2 partition of pcd_s default;
select c.relname, pg_get_partition_constraintdef(c.oid) from pg_class c where relname like 'pcd\_%' order by 1;
select pg_get_partition_constraintdef('pcd_l'::regclass) is null, pg_get_partition_constraintdef(0) is null;
