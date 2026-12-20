-- result scale of each operator
SELECT 1.5 + 2.25, 1.5 - 2.25, 1.5 * 2.25, 1.5 / 2.25, 1.5 % 2.25, -1.50, +1.50;
SELECT 1.000 + 2.5, 100 * 0.001, 0.1 + 0.2, 0.1 * 0.1, 10000 - 0.0001, 99999999999999999999 + 1, 0.5 - 0.50;
SELECT 123456789.123456789 * 987654321.987654321, 1.5e10 * 1.5e10, 0.000001 * 0.000001;
SELECT 1 / 3.0, 10 / 3.0, 1.0 / 3, 2 / 3.00000, 1::numeric / 3, 1e10::numeric / 7, 100 / 3.0, 1 / 7.0000000000000000000000000001;
SELECT 7.5 % 2, 7 % 2.5, -7 % 3.0, 7 % -3.0, 7.50 % 2.5, 0.3 % 0.1;
SELECT 12.0 ^ 2, 2 ^ 0.5, 2.5 ^ 3, 10.0 ^ -3, @ -1.5, @ 1.50;
SELECT 1.5 + 1.5, pg_typeof(1.5 + 1), pg_typeof(1.5 * 1.5::float8), pg_typeof(1 / 3.0);
-- NaN and infinity
SELECT 'NaN'::numeric + 1, 'NaN'::numeric * 0, 'NaN'::numeric - 'NaN', 'NaN'::numeric / 0, 'NaN'::numeric % 5, -'NaN'::numeric;
SELECT 'Infinity'::numeric + 1, 'Infinity'::numeric - 1, 'Infinity'::numeric * 2, 'Infinity'::numeric * -2, 'Infinity'::numeric / 2, 1 / 'Infinity'::numeric, -'Infinity'::numeric;
SELECT 'Infinity'::numeric + 'Infinity', 'Infinity'::numeric - '-Infinity', '-Infinity'::numeric - 'Infinity', 'Infinity'::numeric % 5, 5 % 'Infinity'::numeric, -5 % 'Infinity'::numeric;
SELECT 'Infinity'::numeric - 'Infinity';
SELECT 'Infinity'::numeric * 0;
SELECT 'Infinity'::numeric / 'Infinity';
SELECT 'Infinity'::numeric % 'Infinity';
SELECT 'Infinity'::numeric / 0;
-- division by zero
SELECT 1 / 0.0;
SELECT 1 % 0.0;
SELECT 1.5 / 0;
SELECT 0 / 0.0;
SELECT div(1, 0);
SELECT mod(1, 0.00);
-- overflow
SELECT repeat('9', 131072)::numeric + 1;
SELECT repeat('9', 131072)::numeric * 10;
SELECT repeat('9', 131072)::numeric - -1;
-- round, trunc, ceil, floor, abs, sign
SELECT round(2.5), round(3.5), round(-2.5), round(0.5), round(1.2345, 2), round(1.5, 0), round(1234.5678, -2), round(1.995, 2), round(-1.995, 2), round(0.004, 2);
SELECT round(1.5, 5), round(1234, 2), round(1234, -2), round(1250, -2), round(1350, -2), round(0, 2), round(99.5), round(9.99, 1), round(99999.99999, 4);
SELECT round('NaN'::numeric), round('Infinity'::numeric), round('-Infinity'::numeric, 2), round('NaN'::numeric, 2), round(1.5, -5000), round(15, -1), round(-15, -1);
SELECT length(round(1.5, 2147483647)::text), length(round(1.5, 16383)::text), length(round(1.5, 16384)::text);
SELECT round(1.5, -2147483648), round(1.5, -2147483647), round(12345, -3000);
SELECT trunc(1.99), trunc(-1.99), trunc(1.2345, 2), trunc(1234.5, -2), trunc(1.5, 2), trunc(0.999, 0), trunc(1.5, -5000), trunc(-0.5), trunc(99.99, 1);
SELECT trunc('NaN'::numeric), trunc('Infinity'::numeric, 2), trunc('-Infinity'::numeric), length(trunc(1.5, 2147483647)::text);
SELECT ceil(1.2), ceil(-1.2), ceil(1.0), ceil(0.0001), ceil(-0.0001), ceiling(1.2), ceil('NaN'::numeric), ceil('Infinity'::numeric), ceil(1234.000);
SELECT floor(1.2), floor(-1.2), floor(1.0), floor(0.0001), floor(-0.0001), floor('NaN'::numeric), floor('-Infinity'::numeric), floor(-1234.000);
SELECT abs(-1.50), abs(1.50), abs(0.00), abs('NaN'::numeric), abs('-Infinity'::numeric), @ -2.5, sign(-2.5), sign(2.5), sign(0.0), sign('NaN'::numeric), sign('-Infinity'::numeric), sign('Infinity'::numeric);
-- div, mod, gcd, lcm, factorial
SELECT div(7, 2), div(-7, 2), div(7.5, 2), div(7, -2), div(7.5, 2.5), div(0, 5), div('NaN'::numeric, 1), div('Infinity'::numeric, 2), div(1, 'Infinity'::numeric);
SELECT mod(7::numeric, 2), mod((-7)::numeric, 2), mod(7.5, 2), mod(7::numeric, -2), mod(0::numeric, 5), mod(5.00, 2), mod('NaN'::numeric, 1), mod(1, 'Infinity'::numeric);
SELECT gcd(12::numeric, 18), gcd((-12)::numeric, 18), gcd(0::numeric, 0), gcd(0::numeric, 5), gcd(1.5, 0.25), gcd(12.0, 18), gcd('NaN'::numeric, 1), gcd('Infinity'::numeric, 1);
SELECT lcm(12::numeric, 18), lcm((-12)::numeric, 18), lcm(0::numeric, 5), lcm(1.5, 0.25), lcm(12.0, 18), lcm('NaN'::numeric, 1), lcm('Infinity'::numeric, 1);
SELECT factorial(0), factorial(1), factorial(5), factorial(20), factorial(25), factorial(70);
SELECT factorial(-1);
SELECT factorial(32178);
-- scale, min_scale, trim_scale
SELECT scale(1.2345), scale(100), scale(0.00), scale(1e-10), scale('NaN'::numeric), scale('Infinity'::numeric), scale(-1.50);
SELECT min_scale(1.2300), min_scale(0), min_scale(0.000), min_scale(100), min_scale(1e-10), min_scale('NaN'::numeric), min_scale(12.3456);
SELECT trim_scale(1.2300), trim_scale(100.00), trim_scale(0.000), trim_scale(1e-10), trim_scale('NaN'::numeric), trim_scale(-5.500), trim_scale(10);
-- sqrt, exp, ln, log, power
SELECT sqrt(2::numeric), sqrt(4::numeric), sqrt(0::numeric), sqrt(2.0000), sqrt(1e10), sqrt(0.0001), sqrt(1e-10), sqrt(123456789.123456789), sqrt(0.0), sqrt('NaN'::numeric), sqrt('Infinity'::numeric);
SELECT sqrt((-1)::numeric);
SELECT sqrt('-Infinity'::numeric);
SELECT exp(1::numeric), exp(0::numeric), exp((-1)::numeric), exp(10::numeric), exp(100::numeric), exp(0.5), exp(1.000), exp((-100)::numeric), exp('NaN'::numeric), exp('Infinity'::numeric), exp('-Infinity'::numeric);
SELECT exp(10000::numeric);
SELECT exp(7000::numeric);
SELECT ln(2::numeric), ln(1.0), ln(10::numeric), ln(0.5), ln(1e100), ln(123456789::numeric), ln(1.0000001), ln('NaN'::numeric), ln('Infinity'::numeric);
SELECT ln(0::numeric);
SELECT ln((-1)::numeric);
SELECT ln('-Infinity'::numeric);
SELECT log(100::numeric), log10(1000::numeric), log(2, 8), log(1.5, 3), log(10, 1000), log(0.5, 0.25), log10(0.001), log10(1::numeric), log(2.5), log('NaN'::numeric), log('Infinity'::numeric), log10('Infinity'::numeric);
SELECT log(0::numeric);
SELECT log((-1)::numeric);
SELECT log(0, 5);
SELECT log(1, 5);
SELECT log(2, 0);
SELECT log(-2, 5);
SELECT log10(0::numeric);
SELECT log10((-1)::numeric);
SELECT power(2::numeric, 10), power(2, 0.5), power(2::numeric, -2), power(0::numeric, 0), power(2.5, 3), power(10::numeric, -3), power(1.1, 100), power(0::numeric, 5), power(1::numeric, 1000000), power((-2)::numeric, 3), power((-2)::numeric, 4), power(4, 0.5);
SELECT power(2, 10.0), power(2.0, 10), power(1.5, 2), power(10::numeric, 20), power(10::numeric, -20), power(0.5, 10), power(100, 0.5), power(2::numeric, 100);
SELECT power('NaN'::numeric, 0), power(1, 'NaN'::numeric), power('NaN'::numeric, 2), power('Infinity'::numeric, 2), power('Infinity'::numeric, -2), power(2, 'Infinity'::numeric), power(0.5, 'Infinity'::numeric), power(2, '-Infinity'::numeric);
SELECT power(-1, 'Infinity'::numeric);
SELECT power('-Infinity'::numeric, 3), power('-Infinity'::numeric, 2), power('-Infinity'::numeric, 0), power('-Infinity'::numeric, -3);
SELECT power('-Infinity'::numeric, 0.5);
SELECT power(0::numeric, -1);
SELECT power(-8, 1 / 3.0);
SELECT power(10::numeric, 200000);
SELECT power(2, 'Infinity'::numeric) = 'Infinity'::numeric;
-- width_bucket
SELECT width_bucket(5.35, 0.024, 10.06, 5), width_bucket((-1)::numeric, 0, 10, 5), width_bucket(11::numeric, 0, 10, 5), width_bucket(0::numeric, 0, 10, 5), width_bucket(10::numeric, 0, 10, 5), width_bucket(9.99, 0, 10, 5);
SELECT width_bucket(5::numeric, 10, 0, 5), width_bucket(11::numeric, 10, 0, 5), width_bucket((-1)::numeric, 10, 0, 5), width_bucket(10::numeric, 10, 0, 5), width_bucket(0::numeric, 10, 0, 5), width_bucket(5.5, 10, 0, 100);
SELECT width_bucket('NaN'::numeric, 0, 10, 5);
SELECT width_bucket(5, 'NaN'::numeric, 10, 5);
SELECT width_bucket('Infinity'::numeric, 0, 10, 5);
SELECT width_bucket(5, 0, 'Infinity'::numeric, 5);
SELECT width_bucket(5::numeric, 0, 10, 0);
SELECT width_bucket(5::numeric, 0, 10, -1);
SELECT width_bucket(5::numeric, 3, 3, 5);
SELECT width_bucket(5::numeric, 0, 10, 2147483647);
