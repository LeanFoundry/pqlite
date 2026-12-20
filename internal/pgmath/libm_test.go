package pgmath

import (
	"math"
	"math/big"
	"testing"
)

// The rows of expm1, log1p, sinh, cosh, tanh, asinh, acosh and atanh come from perl's POSIX module
// inside the reference server's container (Debian 12, glibc 2.36-9+deb12u14), whose libm selects the
// FMA builds of exp, log, expm1 and log1p on a CPU with FMA; they are inputs where the generic build
// (GLIBC_TUNABLES=glibc.cpu.hwcaps=-FMA,-AVX2,-FMA4) gives another result. The other rows come from
// the host's glibc 2.43 on x86_64, whose exp, log and pow are the algorithm of glibc 2.36 in the
// same FMA build. The trigonometric functions are correctly rounded here and almost always in glibc
// (about 1 row in 1000 differs; the rows are ones where it does not).

var expRows = [][2]float64{
	{-0x1.a3ff5059778aep+4, 0x1.180a9ffa0338ep-38},
	{-0x1.0baeda26c5e54p+4, 0x1.d1c25138d042ap-25},
	{0x1.8f4c887841c90p+2, 0x1.002f4e891448bp+9},
	{0x1.b9ba9c87d7748p+3, 0x1.e2b51a0536050p+19},
	{0x1.8878f21705378p+4, 0x1.4f245046e1a82p+35},
	{0x1.dd8051e0b0580p+0, 0x1.9d475d13f349ep+2},
}

var expBigRows = [][2]float64{
	{-0x1.a2fc9f57b4114p+7, 0x1.b302aa5dee4ccp-303},
	{-0x1.2ebe91cabfe42p+8, 0x1.2cb0e6f6ab7a2p-437},
	{0x1.45ff18700ba5ap+9, 0x1.8b588acd85a0fp+940},
	{-0x1.c21610dcfa188p+8, 0x1.954f217618078p-650},
	{-0x1.7f8b4b7671535p+8, 0x1.954973752dabbp-554},
	{0x1.75a1d6eb87750p+5, 0x1.4d10cd1584089p+67},
}

var expm1Rows = [][2]float64{
	{0x1.6c97fc82ad48p-2, 0x1.b5f0ea8705f4bp-2},
	{-0x1.0a5cf2537ad8p-2, -0x1.d5137d5af6b25p-3},
	{0x1.4aca1858ea1p-3, 0x1.6700826883c53p-3},
	{0x1.7cbfcedbc07p-3, 0x1.a27106b1219efp-3},
	{0x1.37147b2aafap-2, 0x1.6b80b84b8ec1bp-2},
	{0x1.a60a3f4a0c6p-3, 0x1.d4ac623af4175p-3},
	{0x1.eb92d8dcf27p-1, 0x1.9caa1109f57fep+0},
	{0x1.ee70333ad708p-1, 0x1.a06a7fb7a7447p+0},
	{-0x1.2d69d0c2c468p-2, -0x1.051a67b035e0bp-2},
	{0x1.774bf4bf4ddp-2, 0x1.c54d38daf93b2p-2},
}

var log1pRows = [][2]float64{
	{0x1.9a5f90d483806p-2, 0x1.59198b41eecd7p-2},
	{0x1.edf972784d1a4p-3, 0x1.ba86c925a082cp-3},
	{0x1.26f77807dca1bp-1, 0x1.d1e0719f6649cp-2},
	{-0x1.2f9fc9b8252dcp-3, -0x1.48a2dfaf0de0cp-3},
	{0x1.8da68be0bad32p-2, 0x1.4ff9fb7bc7b74p-2},
	{0x1.6625c91bdcb26p-2, 0x1.331ec05a8286bp-2},
	{0x1.11d627c3e0586p-2, 0x1.e556e6657c0eep-3},
	{-0x1.33042942ac4eep-2, -0x1.6cf901bd1bf2dp-2},
	{0x1.1e30b848aef26p-2, 0x1.f8bddbc65942fp-3},
	{-0x1.d38ee3665395cp-3, -0x1.09610afedf642p-2},
}

var sinhRows = [][2]float64{
	{0x1.6c97fc82ad48p-2, 0x1.74589106c1ecdp-2},
	{0x1.4aca1858ea1p-3, 0x1.4c3ac68ea8babp-3},
	{0x1.fdf99f517eb4p-1, 0x1.2b4aa32fd96dfp+0},
	{-0x1.9bc2b71ce3e8p-2, -0x1.a6f2749a230edp-2},
	{-0x1.8e7e73cddc08p-2, -0x1.98a0e1d316d6p-2},
	{-0x1.ae76d9e5a41p-3, -0x1.b1a40e1177f7bp-3},
	{-0x1.0c01679922cp-2, -0x1.0f13607b3a195p-2},
	{0x1.25e0b8b4c868p-2, 0x1.29edb7f70471ap-2},
	{-0x1.2c22db9359298p+3, -0x1.72018843bbdd1p+12},
	{-0x1.a6ec08338c92p+2, -0x1.728e96def6c1ap+8},
}

var tanhRows = [][2]float64{
	{-0x1.607a2b22f29p-3, -0x1.5d09a70ff0007p-3},
	{0x1.13e97d47d528p-1, 0x1.f7f59b497eba1p-2},
	{0x1.4727e4d28fcp-4, 0x1.46763f62393b3p-4},
	{-0x1.d7302f39b34p-5, -0x1.d6ab56b481c07p-5},
	{-0x1.3b9a8592cefp-3, -0x1.3920f96b67069p-3},
	{0x1.be2b3f2a56cp-4, 0x1.bc69a1c89d97ep-4},
	{0x1.1a19cb444b9p-3, 0x1.18547dc99929p-3},
	{-0x1.c07bcfffce6p-4, -0x1.beb32f9fdd6a6p-4},
	{-0x1.8c2609564p-3, -0x1.8747d9e9dc0f2p-3},
	{-0x1.61918b09225p-3, -0x1.5e18e34a15222p-3},
}

var coshRows = [][2]float64{
	{-0x1.c581dcf972bp-3, 0x1.064d5d4a5580fp+0},
	{-0x1.5691748a4278p-1, 0x1.3b7897336c85fp+0},
	{-0x1.6114bf8cd6b8p-2, 0x1.0f5e922df562bp+0},
	{-0x1.2cc519b87195cp+4, 0x1.163206c5e13cbp+26},
	{-0x1.e312fb35856cp+2, 0x1.da40963ba3235p+9},
	{0x1.eea4468f1234p+0, 0x1.c32a92ee10633p+1},
	{-0x1.3e329413fc69cp+4, 0x1.9d653c24130b9p+27},
	{0x1.a81b6d83aa428p+3, 0x1.164ee6324f344p+18},
}

var asinhRows = [][2]float64{
	{-0x1.dae701b918fp-2, -0x1.cb5780fd564bcp-2},
	{-0x1.2f93c555093cp+0, -0x1.01c3046d69f69p+0},
	{0x1.00402c86954p-2, 0x1.fb4c35542c6dfp-3},
	{0x1.4cafae7dc31p-2, 0x1.471864beb2be9p-2},
	{-0x1.dae6cfb47c78p-2, -0x1.cb57539d28caep-2},
	{-0x1.29b38c55de1p-2, -0x1.25a8dd8c9b10ep-2},
}

var acoshRows = [][2]float64{
	{0x1.0fb719a17f08p+0, 0x1.64fdea203a21fp-2},
	{0x1.942212dc5461p+0, 0x1.079914d20f9ccp+0},
	{0x1.14945b8c226ep+0, 0x1.97e45ac9a4f97p-2},
	{0x1.1010ae082d9fp+0, 0x1.68e77b2be593fp-2},
}

var atanhRows = [][2]float64{
	{-0x1.8480c620f14p-3, -0x1.894437d1986ep-3},
	{-0x1.c478228b356p-3, -0x1.cc0df5b8422a3p-3},
	{-0x1.d771b3e2b6dp-3, -0x1.e00bf95440a6cp-3},
	{0x1.d3b16611f39p-1, 0x1.8c4cdd5a42a76p+0},
}

var sinRows = [][2]float64{
	{-0x1.4e9e07bcc99a0p+2, 0x1.bd55fa5efcc9ap-1},
	{0x1.2cd6709361e00p+0, 0x1.d8723bfb446adp-1},
	{-0x1.869686264583dp+2, 0x1.6f2700ac01fc1p-3},
	{0x1.f768a7250fba0p-1, 0x1.aa2180740e062p-1},
	{0x1.f9dedcfbfe080p-1, 0x1.ab7d97f0f9666p-1},
	{0x1.9963392e751f0p+1, -0x1.d0a11d49821adp-5},
}

var sinLargeRows = [][2]float64{
	{-0x1.83bc542b2671bp-3, -0x1.816c6a82e541cp-3},
	{0x1.12a79b911d9dep-19, 0x1.12a79b911ccb2p-19},
	{-0x1.b4e7adf034eedp-6, -0x1.b4da6c8b1f0fep-6},
	{-0x1.8d716ef51caf1p+0, -0x1.ffea1751e05dbp-1},
	{-0x1.7bb1b9afb93a7p+14, 0x1.af3fc69aea38cp-3},
	{0x1.85e9d37331cf9p-10, 0x1.85e9ca071b3d9p-10},
}

var cosRows = [][2]float64{
	{0x1.505979b95a2c2p+2, 0x1.0895e471a6afdp-1},
	{-0x1.a84d4193db248p+1, -0x1.f85579e4cc88bp-1},
	{-0x1.46fb9f97b7c8fp+2, 0x1.8baae8a1b8914p-2},
	{0x1.23d7a08ea6b48p+3, -0x1.e86a2edc2344ap-1},
	{0x1.852cf856fba30p+0, 0x1.9e2a6554680d3p-5},
	{0x1.0b64c2d6e0e02p+3, -0x1.ecca1429d6da9p-2},
}

var tanRows = [][2]float64{
	{-0x1.34a8b473f9206p+2, 0x1.20a7d2cd721f0p+3},
	{-0x1.2596c69ed16dap+2, -0x1.fd13fbf50555ep+2},
	{-0x1.6ed648c842a66p+2, 0x1.3addc059793e3p-1},
	{-0x1.aff36987e6060p+0, 0x1.116827524818ep+3},
	{0x1.06cae463511aap+3, -0x1.55d675610be96p+1},
	{-0x1.3fbd6f3fb8112p+1, 0x1.80192f45d595ep-1},
}

var asinRows = [][2]float64{
	{0x1.3be3e8525abfep-1, 0x1.546c90021ab32p-1},
	{-0x1.209107a484aacp-2, -0x1.248776dd19918p-2},
	{-0x1.76e9870113d42p-1, -0x1.a4ab71deb3c64p-1},
	{-0x1.dab3da6d0e738p-1, -0x1.2fce5debee859p+0},
	{0x1.90e0c722da7acp-1, 0x1.cc807fc1ef9a8p-1},
	{-0x1.3db7b1aa83288p-3, -0x1.3f0187bfe2c92p-3},
}

var acosRows = [][2]float64{
	{0x1.9adb03e9b94b4p-2, 0x1.286ed759528cdp+0},
	{-0x1.9d13e47e9ab3ap-1, 0x1.4137451718fdep+1},
	{-0x1.8a759ceaa5b40p-2, 0x1.f75b43cb4bee0p+0},
	{-0x1.fb51b9a4b11eap-1, 0x1.80cd76bf4868bp+1},
	{-0x1.c9691c595a1b0p-2, 0x1.04557afc9bbe8p+1},
	{0x1.8474c318666b0p-3, 0x1.6145580712a8ep+0},
}

var atanRows = [][2]float64{
	{0x1.c7b4d7d092680p-4, 0x1.c5d70b443a60cp-4},
	{-0x1.85725ffa2bca8p+1, -0x1.40d4d26771db0p+0},
	{-0x1.a0d3746f7130ap+1, -0x1.45d9cab5bc020p+0},
	{-0x1.acba175fa2590p+0, -0x1.0851e4da2babcp+0},
	{0x1.4b10239ea8f80p-1, 0x1.25e193baf9bd2p-1},
	{0x1.d8bd7369e368cp+1, 0x1.4e6e8eda7b2c8p+0},
}

var powRows = [][3]float64{
	{0x1.bd72459d00603p+2, 0x1.e87d9168872c8p+3, 0x1.a867f1b8196a4p+42},
	{0x1.144e43d5091ffp+3, -0x1.58c093974294ap+3, 0x1.684e6a4112a66p-34},
	{0x1.5494dd1c77124p+1, -0x1.59059fb50ee60p+0, 0x1.11d6ad8be26d5p-2},
	{0x1.f591372bc8e50p+0, -0x1.88c17b8767eb1p+0, 0x1.6ce6dd6ad4444p-2},
	{0x1.a36cbd55a9c83p+7, 0x1.763db1eacbc38p+0, 0x1.35a151453d93bp+11},
	{0x1.6341947f9356fp+22, 0x1.27a7d5d1c2546p+1, 0x1.e04431387e3edp+51},
	{-0x1.d06d3ff5d6ee7p+2, -0x1.4000000000000p+2, -0x1.a0df72b7106dap-15},
	{0x1.63a9e42b74590p+0, 0x1.d000000000000p+4, 0x1.b08c9ac2e7920p+13},
	{0x1.1b94da41de084p+3, 0x1.e000000000000p+3, 0x1.28fe80cc7a380p+47},
	{0x1.866d9bbaa6d16p-8, 0x1.a9cca5155e913p+5, 0x1.86b6d668ffd16p-394},
	{0x1.a909bb70bdb17p-8, 0x1.cd27e8e1c0841p+6, 0x1.02dfa1896d356p-838},
	{0x1.37dc386804eb7p+1, 0x1.0f6e5e40ad644p+8, 0x1.a678ee1001544p+348},
	{0x1.68c476653b18ep+75, -0x1.b55a454865ab4p+0, 0x1.0442cd7a75878p-129},
	{0x1.74e041ae99dafp+670, 0x1.59c8418dc8fe8p+0, 0x1.a2b64bb6826c9p+905},
	{0x1.413157dda792ep+288, -0x1.5d6dc4f77fb00p-7, 0x1.e62f1556be89fp-4},
	{0x1.57e0530c70f7dp-1, 0x1.56700ce9780d6p+16, 0x0.0p+0},
	{0x1.4b35a895bc013p+0, 0x1.1a6edc0043820p+16, math.Inf(1)},
	{0x1.3286cd7401099p-1, -0x1.1c8c58cae2388p+14, math.Inf(1)},
}

var atan2Rows = [][3]float64{
	{0x1.79454579ff26fp-1, -0x1.cc2dc2f0cacf6p-11, 0x1.926dc5c4f6c0ep+0},
	{-0x1.ab35c4aef6588p+0, -0x1.67fb4ec99a600p-1, -0x1.f833fd0e50e34p+0},
	{-0x1.c77ae17a689e2p+12, -0x1.053b609b48537p+14, -0x1.5d81fae8f63efp+1},
	{0x1.50f3de57cc698p+2, -0x1.c5b8a6a053978p+1, 0x1.14e8e7a7fc9c7p+1},
	{0x1.f3ad126a91eebp+14, 0x1.29f07eb852243p+1, 0x1.921af01d962f5p+0},
	{-0x1.6c876f903c97fp+2, 0x1.a94644f108310p+2, -0x1.6ad27e6f8510dp-1},
	{0x1.7f0b1b5a47debp+11, -0x1.24733a168d078p-2, 0x1.9225d0e55460fp+0},
	{0x1.19d3009b57ed8p+2, 0x1.0133d2347ca12p+2, 0x1.a97eb0ccd2818p-1},
}

func TestLibmOracle(t *testing.T) {
	for _, c := range []struct {
		name string
		f    func(float64) float64
		rows [][2]float64
	}{
		{"Exp", Exp, expRows}, {"Exp", Exp, expBigRows}, {"Expm1", Expm1, expm1Rows},
		{"Log1p", Log1p, log1pRows}, {"Sinh", Sinh, sinhRows}, {"Tanh", Tanh, tanhRows}, {"Cosh", Cosh, coshRows},
		{"Asinh", Asinh, asinhRows}, {"Acosh", Acosh, acoshRows}, {"Atanh", Atanh, atanhRows},
		{"Sin", Sin, sinRows}, {"Sin", Sin, sinLargeRows}, {"Cos", Cos, cosRows}, {"Tan", Tan, tanRows},
		{"Asin", Asin, asinRows}, {"Acos", Acos, acosRows}, {"Atan", Atan, atanRows},
	} {
		for _, r := range c.rows {
			if got := c.f(r[0]); math.Float64bits(got) != math.Float64bits(r[1]) {
				t.Errorf("%s(%x) = %x, want %x", c.name, r[0], got, r[1])
			}
		}
	}
	for _, r := range powRows {
		if got := Pow(r[0], r[1]); math.Float64bits(got) != math.Float64bits(r[2]) {
			t.Errorf("Pow(%x, %x) = %x, want %x", r[0], r[1], got, r[2])
		}
	}
	for _, r := range atan2Rows {
		if got := Atan2(r[0], r[1]); math.Float64bits(got) != math.Float64bits(r[2]) {
			t.Errorf("Atan2(%x, %x) = %x, want %x", r[0], r[1], got, r[2])
		}
	}
}

// TestLibmPins are results that PostgreSQL 18.7 on glibc 2.36 returned (tests/golden/types/float/math.out).
func TestLibmPins(t *testing.T) {
	for _, c := range []struct {
		name      string
		got, want float64
	}{
		{"Sin(1)", Sin(1), 0.8414709848078965},
		{"Cos(1)", Cos(1), 0.5403023058681398},
		{"Tan(1)", Tan(1), 1.5574077246549023},
		{"Asin(0.5)", Asin(0.5), 0.5235987755982989},
		{"Acos(0.5)", Acos(0.5), 1.0471975511965979},
		{"Atan(1)", Atan(1), 0.7853981633974483},
		{"Atan2(1, -1)", Atan2(1, -1), 2.356194490192345},
		{"Sinh(1)", Sinh(1), 1.1752011936438014},
		{"Cosh(1)", Cosh(1), 1.5430806348152437},
		{"Tanh(1)", Tanh(1), 0.7615941559557649},
		{"Asinh(1)", Asinh(1), 0.881373587019543},
		{"Acosh(2)", Acosh(2), 1.3169578969248166},
		{"Atanh(0.5)", Atanh(0.5), 0.5493061443340548},
		{"Erf(0.5)", Erf(0.5), 0.5204998778130465},
		{"Erfc(0.5)", Erfc(0.5), 0.4795001221869535},
		{"Tgamma(5)", Tgamma(5), 24},
		{"Tgamma(0.5)", Tgamma(0.5), 1.772453850905516},
		{"Lgamma(100)", first(Lgamma(100)), 359.13420536957545},
		{"Lgamma(-0.5)", first(Lgamma(-0.5)), 1.2655121234846454},
	} {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}

func first(f float64, _ int) float64 { return f }

func TestGammaSigns(t *testing.T) {
	for _, c := range []struct {
		x    float64
		sign int
	}{{0.5, 1}, {-0.5, -1}, {-1.5, 1}, {-2.5, -1}, {-3.5, 1}, {-10.5, -1}, {-27.5, 1}, {0, 1}, {math.Copysign(0, -1), -1}} {
		if _, sign := Lgamma(c.x); sign != c.sign {
			t.Errorf("sign of gamma(%v) = %d, want %d", c.x, sign, c.sign)
		}
	}
	// Tgamma is correctly rounded: exact (correctly rounded) at the factorials, at the values below,
	// and within 1e-13 of Go's math.Gamma elsewhere.
	f := big.NewInt(1)
	for n := 1; n <= 171; n++ {
		want, _ := new(big.Float).SetInt(f).Float64()
		if got := Tgamma(float64(n)); got != want {
			t.Errorf("Tgamma(%d) = %v, want %v", n, got, want)
		}
		f.Mul(f, big.NewInt(int64(n)))
	}
	for _, c := range [][2]float64{{1.5, 0.886226925452758}, {-0.5, -3.544907701811032}, {-2.5, -0.9453087204829419}, {0x1p-1000, 0x1p1000}, {-0x1p-1000, -0x1p1000}} {
		if got := Tgamma(c[0]); got != c[1] {
			t.Errorf("Tgamma(%v) = %v, want %v", c[0], got, c[1])
		}
	}
	for x := -60.37; x < 171; x += 0.731 {
		got, want := Tgamma(x), math.Gamma(x)
		if want != 0 && math.Abs(got-want) > 1e-13*math.Abs(want) { // Go's Gamma loses digits above 100
			t.Errorf("Tgamma(%v) = %v, Go's Gamma gives %v", x, got, want)
		}
	}
	if got := Tgamma(-3); !math.IsNaN(got) {
		t.Errorf("Tgamma(-3) = %v, want NaN", got)
	}
	if got := Tgamma(172); !math.IsInf(got, 1) {
		t.Errorf("Tgamma(172) = %v, want +Inf", got)
	}
}

// TestTrigHard: the arguments near multiples of pi/2 and the very large ones, where the reduction
// needs the digits of pi far beyond a double's, give the values of the series at high precision.
func TestTrigHard(t *testing.T) {
	for _, c := range []struct {
		name      string
		got, want float64
	}{
		{"Sin(1e22)", Sin(1e22), -0.8522008497671888},
		{"Cos(1e22)", Cos(1e22), 0.523214785395139},
		{"Sin(pi)", Sin(math.Pi), 1.2246467991473532e-16},
		{"Cos(pi/2)", Cos(math.Pi / 2), 6.123233995736766e-17},
		{"Tan(pi/2)", Tan(math.Pi / 2), 1.633123935319537e+16},
		{"Sin(1e-300)", Sin(1e-300), 1e-300},
		{"Sin(MaxFloat64)", Sin(math.MaxFloat64), 0.004961954789184062},
		{"Atan(1e300)", Atan(1e300), math.Pi / 2},
		{"Atan(-1e-300)", Atan(-1e-300), -1e-300},
		{"Asin(1e-300)", Asin(1e-300), 1e-300},
		{"Acos(1e-300)", Acos(1e-300), math.Pi / 2},
	} {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}
