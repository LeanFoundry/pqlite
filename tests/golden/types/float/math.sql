-- rounding
SELECT round(2.5::float8), round(-2.5::float8), round(0.5::float8), trunc(-2.7::float8), floor(-2.5::float8), ceil(-2.5::float8), ceiling(2.1::float8);
SELECT round('Infinity'::float8), floor('-Infinity'::float8), trunc('NaN'::float8), round(-0.4::float8), ceil(-0.4::float8);
SELECT round(2.5::float4), floor(1.5::float4), pg_typeof(round(2.5::float4)), pg_typeof(floor(1::int4));
SELECT sign(-3.0::float8), sign(0::float8), sign('-0'::float8), sign('NaN'::float8), sign('-Infinity'::float8);
-- trigonometry in radians
SELECT sin(1::float8), cos(1::float8), tan(1::float8), cot(1::float8);
SELECT asin(0.5::float8), acos(0.5::float8), atan(1::float8), atan2(1::float8, -1::float8);
SELECT sin('Infinity'::float8);
SELECT asin(2::float8);
SELECT acos('NaN'::float8), atan('Infinity'::float8), atan2('NaN'::float8, 1);
SELECT pi(), degrees(pi()), radians(180::float8);
-- trigonometry in degrees: exact at the special angles
SELECT x, sind(x), cosd(x), tand(x), cotd(x) FROM (VALUES (0::float8), (30), (45), (60), (90), (135), (180), (210), (270), (300), (360), (-45), (720)) t(x) ORDER BY 1;
SELECT x, asind(x), acosd(x), atand(x) FROM (VALUES (-1::float8), (-0.5), (0), (0.5), (1)) t(x) ORDER BY 1;
SELECT atan2d(1, 1), atan2d(-1, 0), atan2d(0, -1), atand('Infinity'::float8);
SELECT sind('Infinity'::float8);
SELECT acosd(1.5::float8);
-- hyperbolic
SELECT sinh(1::float8), cosh(1::float8), tanh(1::float8), asinh(1::float8), acosh(2::float8), atanh(0.5::float8);
SELECT sinh('Infinity'::float8), cosh('-Infinity'::float8), tanh('Infinity'::float8), asinh('-Infinity'::float8), acosh('Infinity'::float8);
SELECT acosh(0.5::float8);
SELECT atanh(1::float8);
SELECT atanh(2::float8);
SELECT cosh(1000::float8);
-- erf, gamma
SELECT erf(0.5::float8), erfc(0.5::float8), erf('Infinity'::float8), erfc('-Infinity'::float8);
SELECT gamma(5::float8), gamma(0.5::float8), lgamma(100::float8), lgamma(-0.5::float8);
SELECT gamma('-Infinity'::float8);
SELECT gamma(0::float8);
SELECT gamma(-1::float8);
SELECT gamma(200::float8);
SELECT lgamma(1e308::float8);
-- width_bucket
SELECT width_bucket(5.5::float8, 0, 10, 5), width_bucket(-1::float8, 0, 10, 5), width_bucket(10::float8, 0, 10, 5), width_bucket(5::float8, 10, 0, 4);
SELECT width_bucket(1::float8, 0, 10, 0);
SELECT width_bucket('NaN'::float8, 0, 10, 5);
-- with columns and integer arguments
CREATE TABLE m (x float8, i int);
INSERT INTO m VALUES (1.25, 1), (-7.5, 2), (NULL, 3);
SELECT i, round(x), floor(x), sign(x), degrees(x), round(i) FROM m ORDER BY i;
SELECT round(avg(x)), floor(sum(x)) FROM m;
DROP TABLE m;
