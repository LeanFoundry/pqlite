-- information_schema.domains and domain_constraints over the domains of a user
CREATE SCHEMA isd;
CREATE DOMAIN isd.pos AS integer CHECK (VALUE > 0);
CREATE DOMAIN isd.nn AS varchar(10) NOT NULL DEFAULT 'none';
CREATE DOMAIN isd.num AS numeric(8,2) CONSTRAINT isd_num_big CHECK (VALUE < 1000);
CREATE DOMAIN isd.ts AS timestamp(3);
CREATE DOMAIN isd.arr AS integer[];
CREATE DOMAIN isd.sub AS isd.pos CHECK (VALUE < 10);
SELECT domain_schema, domain_name, data_type, character_maximum_length, character_octet_length, numeric_precision, numeric_precision_radix, numeric_scale, datetime_precision, domain_default, udt_schema, udt_name, dtd_identifier
  FROM information_schema.domains WHERE domain_schema = 'isd' ORDER BY domain_name;
SELECT constraint_schema, constraint_name, domain_schema, domain_name, is_deferrable, initially_deferred
  FROM information_schema.domain_constraints WHERE domain_schema = 'isd' ORDER BY constraint_name;
CREATE TABLE isd.isd_t (a isd.pos, b isd.nn, c isd.sub);
SELECT column_name, data_type, domain_schema, domain_name, udt_name, is_nullable, column_default
  FROM information_schema.columns WHERE table_schema = 'isd' AND table_name = 'isd_t' ORDER BY ordinal_position;
SELECT table_name, table_type FROM information_schema.tables WHERE table_schema = 'isd' ORDER BY 1;
ALTER DOMAIN isd.pos DROP CONSTRAINT pos_check;
SELECT constraint_name, domain_name FROM information_schema.domain_constraints WHERE domain_schema = 'isd' ORDER BY 1;
DROP SCHEMA isd CASCADE;
