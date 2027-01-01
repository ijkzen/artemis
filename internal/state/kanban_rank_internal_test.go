package state

import (
	"database/sql"
	"math/rand"
	"path/filepath"
	"testing"
)

func rankStrPtr(s string) *string { return &s }

// Upstream reference vectors pin exact byte-for-byte parity with
// rocicorp/fractional-indexing generateKeyBetween defaults.
func TestKanbanRankReferenceVectors(t *testing.T) {
	t.Parallel()

	type vec struct {
		a, b *string
		want string
	}
	cases := []vec{
		{nil, nil, "a0"},
		{rankStrPtr("a0"), nil, "a1"},
		{nil, rankStrPtr("a0"), "Zz"},
		{rankStrPtr("a1"), rankStrPtr("a2"), "a1V"},
		{rankStrPtr("a0"), rankStrPtr("a1"), "a0V"},
		{nil, rankStrPtr("Zz"), "Zy"},
		{rankStrPtr("Zz"), nil, "a0"},
		{nil, rankStrPtr("A00000000000000000000000000V"), "A00000000000000000000000000G"},
		{rankStrPtr("A00000000000000000000000000U"), rankStrPtr("A00000000000000000000000000V"), "A00000000000000000000000000UV"},
		{rankStrPtr("zzzzzzzzzzzzzzzzzzzzzzzzzzzz"), nil, "zzzzzzzzzzzzzzzzzzzzzzzzzzzzV"},
		{nil, rankStrPtr("ZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"), "ZZ"},
		{rankStrPtr("a0"), nil, "a1"},
		{rankStrPtr("a1"), nil, "a2"},
		{rankStrPtr("a2"), nil, "a3"},
		{rankStrPtr("a3"), nil, "a4"},
		{rankStrPtr("a4"), nil, "a5"},
		{rankStrPtr("a5"), nil, "a6"},
		{rankStrPtr("a6"), nil, "a7"},
		{rankStrPtr("a7"), nil, "a8"},
		{rankStrPtr("a8"), nil, "a9"},
		{rankStrPtr("a9"), nil, "aA"},
		{rankStrPtr("aA"), nil, "aB"},
		{rankStrPtr("aB"), nil, "aC"},
		{rankStrPtr("aC"), nil, "aD"},
		{rankStrPtr("aD"), nil, "aE"},
		{rankStrPtr("aE"), nil, "aF"},
		{nil, rankStrPtr("a0"), "Zz"},
		{nil, rankStrPtr("Zz"), "Zy"},
		{nil, rankStrPtr("Zy"), "Zx"},
		{nil, rankStrPtr("Zx"), "Zw"},
		{nil, rankStrPtr("Zw"), "Zv"},
		{nil, rankStrPtr("Zv"), "Zu"},
		{nil, rankStrPtr("Zu"), "Zt"},
		{nil, rankStrPtr("Zt"), "Zs"},
		{nil, rankStrPtr("Zs"), "Zr"},
		{nil, rankStrPtr("Zr"), "Zq"},
		{nil, rankStrPtr("Zq"), "Zp"},
		{nil, rankStrPtr("Zp"), "Zo"},
		{nil, rankStrPtr("Zo"), "Zn"},
		{nil, rankStrPtr("Zn"), "Zm"},
		{nil, rankStrPtr("Zm"), "Zl"},
		{rankStrPtr("aE"), rankStrPtr("Zm"), "Zn"},
		{rankStrPtr("Zz"), rankStrPtr("a0"), "ZzV"},
		{rankStrPtr("Zz"), rankStrPtr("Zr"), "Zs"},
		{rankStrPtr("Zy"), rankStrPtr("Zt"), "Zu"},
		{rankStrPtr("Zx"), rankStrPtr("a1"), "Zy"},
		{rankStrPtr("Zu"), rankStrPtr("A00000000000000000000000000V"), "A00000000000000000000000001"},
		{rankStrPtr("aB"), rankStrPtr("A00000000000000000000000000V"), "A00000000000000000000000001"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("Zv"), "A00000000000000000000000001"},
		{rankStrPtr("Zr"), rankStrPtr("Zs"), "ZrV"},
		{rankStrPtr("a0"), rankStrPtr("a7"), "a1"},
		{rankStrPtr("Zx"), rankStrPtr("a2"), "Zy"},
		{rankStrPtr("ZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"), rankStrPtr("a2"), "Za"},
		{rankStrPtr("Zp"), rankStrPtr("Zr"), "Zq"},
		{rankStrPtr("Zt"), rankStrPtr("Zz"), "Zu"},
		{rankStrPtr("Zz"), rankStrPtr("a0"), "ZzV"},
		{rankStrPtr("a3"), rankStrPtr("a8"), "a4"},
		{rankStrPtr("Zn"), rankStrPtr("a7"), "Zo"},
		{rankStrPtr("Zw"), rankStrPtr("A00000000000000000000000000U"), "A00000000000000000000000001"},
		{rankStrPtr("a5"), rankStrPtr("Zr"), "Zs"},
		{rankStrPtr("Zt"), rankStrPtr("a0"), "Zu"},
		{rankStrPtr("aA"), rankStrPtr("Zs"), "Zt"},
		{rankStrPtr("Zy"), rankStrPtr("a0"), "Zz"},
		{rankStrPtr("aC"), rankStrPtr("a2"), "a3"},
		{rankStrPtr("Zz"), rankStrPtr("a4"), "a0"},
		{rankStrPtr("Zy"), rankStrPtr("A00000000000000000000000000V"), "A00000000000000000000000001"},
		{rankStrPtr("a3"), rankStrPtr("a4"), "a3V"},
		{rankStrPtr("a4"), rankStrPtr("Zo"), "Zp"},
		{rankStrPtr("a5"), rankStrPtr("a0"), "a1"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("a1"), "A00000000000000000000000001"},
		{rankStrPtr("a4"), rankStrPtr("A00000000000000000000000000U"), "A00000000000000000000000001"},
		{rankStrPtr("Zu"), rankStrPtr("a7"), "Zv"},
		{rankStrPtr("aA"), rankStrPtr("Zs"), "Zt"},
		{rankStrPtr("aD"), rankStrPtr("Zy"), "Zz"},
		{rankStrPtr("a0"), rankStrPtr("aA"), "a1"},
		{rankStrPtr("a6"), rankStrPtr("a8"), "a7"},
		{rankStrPtr("a0"), rankStrPtr("ZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"), "Za"},
		{rankStrPtr("a7"), rankStrPtr("Zn"), "Zo"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("a9"), "A00000000000000000000000001"},
		{rankStrPtr("Zq"), rankStrPtr("aD"), "Zr"},
		{rankStrPtr("a0"), rankStrPtr("aE"), "a1"},
		{rankStrPtr("aE"), rankStrPtr("a4"), "a5"},
		{rankStrPtr("Zu"), rankStrPtr("Zz"), "Zv"},
		{rankStrPtr("ZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"), rankStrPtr("Zu"), "Za"},
		{rankStrPtr("Zm"), rankStrPtr("a8"), "Zn"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("aB"), "A00000000000000000000000001"},
		{rankStrPtr("a0"), rankStrPtr("Zr"), "Zs"},
		{rankStrPtr("aB"), rankStrPtr("Zz"), "a0"},
		{rankStrPtr("a2"), rankStrPtr("Zo"), "Zp"},
		{rankStrPtr("a2"), rankStrPtr("A00000000000000000000000000V"), "A00000000000000000000000001"},
		{rankStrPtr("a6"), rankStrPtr("Zu"), "Zv"},
		{rankStrPtr("a0"), rankStrPtr("Zr"), "Zs"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("Zu"), "A00000000000000000000000001"},
		{rankStrPtr("a4"), rankStrPtr("a5"), "a4V"},
		{rankStrPtr("Zy"), rankStrPtr("Zt"), "Zu"},
		{rankStrPtr("Zu"), rankStrPtr("Zm"), "Zn"},
		{rankStrPtr("aC"), rankStrPtr("Zs"), "Zt"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("a9"), "A00000000000000000000000001"},
		{rankStrPtr("aE"), rankStrPtr("Zz"), "a0"},
		{rankStrPtr("a0"), rankStrPtr("a7"), "a1"},
		{rankStrPtr("a0"), rankStrPtr("Zp"), "Zq"},
		{rankStrPtr("Zz"), rankStrPtr("a1"), "a0"},
		{rankStrPtr("aB"), rankStrPtr("A00000000000000000000000000U"), "A00000000000000000000000001"},
		{rankStrPtr("Zz"), rankStrPtr("a6"), "a0"},
		{rankStrPtr("a0"), rankStrPtr("Zz"), "ZzV"},
		{rankStrPtr("a2"), rankStrPtr("a3"), "a2V"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("a1"), "A00000000000000000000000001"},
		{rankStrPtr("a1"), rankStrPtr("aA"), "a2"},
		{rankStrPtr("Zn"), rankStrPtr("Zy"), "Zo"},
		{rankStrPtr("a9"), rankStrPtr("Zt"), "Zu"},
		{rankStrPtr("Zu"), rankStrPtr("a0"), "Zv"},
		{rankStrPtr("a1"), rankStrPtr("Zq"), "Zr"},
		{rankStrPtr("a1"), rankStrPtr("a0"), "a0V"},
		{rankStrPtr("aD"), rankStrPtr("a3"), "a4"},
		{rankStrPtr("a0"), rankStrPtr("a1"), "a0V"},
		{rankStrPtr("Zv"), rankStrPtr("Zy"), "Zw"},
		{rankStrPtr("Zy"), rankStrPtr("a2"), "Zz"},
		{rankStrPtr("A00000000000000000000000000U"), rankStrPtr("a7"), "A00000000000000000000000001"},
		{rankStrPtr("Zp"), rankStrPtr("a0"), "Zq"},
		{rankStrPtr("a0"), rankStrPtr("Zq"), "Zr"},
		{rankStrPtr("a2"), rankStrPtr("Zm"), "Zn"},
		{rankStrPtr("A00000000000000000000000000U"), rankStrPtr("A00000000000000000000000000V"), "A00000000000000000000000000UV"},
		{rankStrPtr("aC"), rankStrPtr("Zn"), "Zo"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("Zx"), "A00000000000000000000000001"},
		{rankStrPtr("a0"), rankStrPtr("Zt"), "Zu"},
		{rankStrPtr("ZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"), rankStrPtr("a9"), "Za"},
		{rankStrPtr("Zx"), rankStrPtr("a9"), "Zy"},
		{rankStrPtr("zzzzzzzzzzzzzzzzzzzzzzzzzzzz"), rankStrPtr("a1"), "a2"},
		{rankStrPtr("Zv"), rankStrPtr("a0"), "Zw"},
		{rankStrPtr("a1"), rankStrPtr("a8"), "a2"},
		{rankStrPtr("a6"), rankStrPtr("a2"), "a3"},
		{rankStrPtr("Zy"), rankStrPtr("aD"), "Zz"},
		{rankStrPtr("aB"), rankStrPtr("a1"), "a2"},
		{rankStrPtr("aC"), rankStrPtr("a0"), "a1"},
		{rankStrPtr("aD"), rankStrPtr("a4"), "a5"},
		{rankStrPtr("Zq"), rankStrPtr("zzzzzzzzzzzzzzzzzzzzzzzzzzzz"), "Zr"},
		{rankStrPtr("a0"), rankStrPtr("a4"), "a1"},
		{rankStrPtr("a4"), rankStrPtr("Zo"), "Zp"},
		{rankStrPtr("Zn"), rankStrPtr("a0"), "Zo"},
		{rankStrPtr("a4"), rankStrPtr("a3"), "a3V"},
		{rankStrPtr("Zz"), rankStrPtr("Zq"), "Zr"},
		{rankStrPtr("ZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"), rankStrPtr("Zn"), "Za"},
		{rankStrPtr("Zy"), rankStrPtr("Zm"), "Zn"},
		{rankStrPtr("Zv"), rankStrPtr("a7"), "Zw"},
		{rankStrPtr("a0"), rankStrPtr("Zq"), "Zr"},
		{rankStrPtr("a0"), rankStrPtr("Zv"), "Zw"},
		{rankStrPtr("aC"), rankStrPtr("aD"), "aCV"},
		{rankStrPtr("aB"), rankStrPtr("a2"), "a3"},
		{rankStrPtr("Zp"), rankStrPtr("Zw"), "Zq"},
		{rankStrPtr("ZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"), rankStrPtr("Zt"), "Za"},
		{rankStrPtr("Zx"), rankStrPtr("Zo"), "Zp"},
		{rankStrPtr("a9"), rankStrPtr("Zq"), "Zr"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("a1"), "A00000000000000000000000001"},
		{rankStrPtr("A00000000000000000000000000U"), rankStrPtr("Zp"), "A00000000000000000000000001"},
		{rankStrPtr("Zu"), rankStrPtr("zzzzzzzzzzzzzzzzzzzzzzzzzzzz"), "Zv"},
		{rankStrPtr("a0"), rankStrPtr("Zs"), "Zt"},
		{rankStrPtr("Zv"), rankStrPtr("Zz"), "Zw"},
		{rankStrPtr("Zy"), rankStrPtr("A00000000000000000000000000V"), "A00000000000000000000000001"},
		{rankStrPtr("Zw"), rankStrPtr("A00000000000000000000000000U"), "A00000000000000000000000001"},
		{rankStrPtr("Zz"), rankStrPtr("a2"), "a0"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("a1"), "A00000000000000000000000001"},
		{rankStrPtr("a7"), rankStrPtr("a8"), "a7V"},
		{rankStrPtr("aD"), rankStrPtr("Zq"), "Zr"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("a0"), "A00000000000000000000000001"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("Zv"), "A00000000000000000000000001"},
		{rankStrPtr("a8"), rankStrPtr("aE"), "a9"},
		{rankStrPtr("aB"), rankStrPtr("a0"), "a1"},
		{rankStrPtr("Zu"), rankStrPtr("a5"), "Zv"},
		{rankStrPtr("aE"), rankStrPtr("aD"), "aDV"},
		{rankStrPtr("a0"), rankStrPtr("a1"), "a0V"},
		{rankStrPtr("aC"), rankStrPtr("aA"), "aB"},
		{rankStrPtr("Zv"), rankStrPtr("a5"), "Zw"},
		{rankStrPtr("a0"), rankStrPtr("Zm"), "Zn"},
		{rankStrPtr("a0"), rankStrPtr("Zp"), "Zq"},
		{rankStrPtr("a4"), rankStrPtr("a7"), "a5"},
		{rankStrPtr("Zn"), rankStrPtr("a0"), "Zo"},
		{rankStrPtr("a7"), rankStrPtr("Zz"), "a0"},
		{rankStrPtr("a9"), rankStrPtr("a8"), "a8V"},
		{rankStrPtr("ZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"), rankStrPtr("zzzzzzzzzzzzzzzzzzzzzzzzzzzz"), "Za"},
		{rankStrPtr("a1"), rankStrPtr("Zz"), "a0"},
		{rankStrPtr("Zs"), rankStrPtr("a8"), "Zt"},
		{rankStrPtr("a1"), rankStrPtr("a0"), "a0V"},
		{rankStrPtr("a0"), rankStrPtr("Zm"), "Zn"},
		{rankStrPtr("Zu"), rankStrPtr("aC"), "Zv"},
		{rankStrPtr("Zm"), rankStrPtr("Zu"), "Zn"},
		{rankStrPtr("Zx"), rankStrPtr("Zt"), "Zu"},
		{rankStrPtr("Zm"), rankStrPtr("aE"), "Zn"},
		{rankStrPtr("a0"), rankStrPtr("a1"), "a0V"},
		{rankStrPtr("Zu"), rankStrPtr("a2"), "Zv"},
		{rankStrPtr("a0"), rankStrPtr("a8"), "a1"},
		{rankStrPtr("Zq"), rankStrPtr("a6"), "Zr"},
		{rankStrPtr("a1"), rankStrPtr("Zz"), "a0"},
		{rankStrPtr("Zm"), rankStrPtr("a4"), "Zn"},
		{rankStrPtr("a6"), rankStrPtr("a1"), "a2"},
		{rankStrPtr("Zp"), rankStrPtr("a5"), "Zq"},
		{rankStrPtr("aE"), rankStrPtr("Zm"), "Zn"},
		{rankStrPtr("a3"), rankStrPtr("A00000000000000000000000000U"), "A00000000000000000000000001"},
		{rankStrPtr("Zx"), rankStrPtr("a1"), "Zy"},
		{rankStrPtr("a0"), rankStrPtr("Zs"), "Zt"},
		{rankStrPtr("a4"), rankStrPtr("Zr"), "Zs"},
		{rankStrPtr("a0"), rankStrPtr("zzzzzzzzzzzzzzzzzzzzzzzzzzzz"), "a1"},
		{rankStrPtr("Zz"), rankStrPtr("a2"), "a0"},
		{rankStrPtr("aC"), rankStrPtr("aB"), "aBV"},
		{rankStrPtr("a0"), rankStrPtr("a2"), "a1"},
		{rankStrPtr("a2"), rankStrPtr("Zz"), "a0"},
		{rankStrPtr("a0"), rankStrPtr("ZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"), "Za"},
		{rankStrPtr("Zs"), rankStrPtr("a0"), "Zt"},
		{rankStrPtr("a7"), rankStrPtr("Zp"), "Zq"},
		{rankStrPtr("a1"), rankStrPtr("Zy"), "Zz"},
		{rankStrPtr("Zz"), rankStrPtr("a4"), "a0"},
		{rankStrPtr("a0"), rankStrPtr("a1"), "a0V"},
		{rankStrPtr("A00000000000000000000000000V"), rankStrPtr("Zz"), "A00000000000000000000000001"},
		{rankStrPtr("Zt"), rankStrPtr("a0"), "Zu"},
		{rankStrPtr("A00000000000000000000000000U"), rankStrPtr("a7"), "A00000000000000000000000001"},
		{rankStrPtr("A00000000000000000000000000U"), rankStrPtr("Zv"), "A00000000000000000000000001"},
		{rankStrPtr("a0"), rankStrPtr("zzzzzzzzzzzzzzzzzzzzzzzzzzzz"), "a1"},
		{rankStrPtr("a0"), rankStrPtr("a3"), "a1"},
		{rankStrPtr("a2"), rankStrPtr("a0"), "a1"},
		{rankStrPtr("Zq"), rankStrPtr("a2"), "Zr"},
		{rankStrPtr("a9"), rankStrPtr("Zo"), "Zp"},
		{rankStrPtr("a0"), nil, "a1"},
		{nil, rankStrPtr("a0"), "Zz"},
		{nil, rankStrPtr("Zz"), "Zy"},
		{rankStrPtr("Zy"), rankStrPtr("Zz"), "ZyV"},
		{rankStrPtr("a1"), nil, "a2"},
		{rankStrPtr("a1"), rankStrPtr("a2"), "a1V"},
		{rankStrPtr("ZyV"), rankStrPtr("Zz"), "Zyl"},
		{rankStrPtr("a2"), nil, "a3"},
		{rankStrPtr("Zyl"), rankStrPtr("Zz"), "Zyt"},
		{rankStrPtr("Zy"), rankStrPtr("ZyV"), "ZyG"},
		{rankStrPtr("Zyl"), rankStrPtr("Zyt"), "Zyp"},
		{rankStrPtr("a0"), rankStrPtr("a1"), "a0V"},
		{rankStrPtr("Zyt"), rankStrPtr("Zz"), "Zyx"},
		{rankStrPtr("Zyt"), rankStrPtr("Zyx"), "Zyv"},
		{rankStrPtr("Zyv"), rankStrPtr("Zyx"), "Zyw"},
		{rankStrPtr("Zz"), rankStrPtr("a0"), "ZzV"},
		{rankStrPtr("Zyx"), rankStrPtr("Zz"), "Zyz"},
		{nil, rankStrPtr("Zy"), "Zx"},
		{rankStrPtr("Zyz"), rankStrPtr("Zz"), "ZyzV"},
		{rankStrPtr("a1V"), rankStrPtr("a2"), "a1l"},
		{rankStrPtr("a0V"), rankStrPtr("a1"), "a0l"},
		{rankStrPtr("a1l"), rankStrPtr("a2"), "a1t"},
		{rankStrPtr("Zyv"), rankStrPtr("Zyw"), "ZyvV"},
		{rankStrPtr("Zyx"), rankStrPtr("Zyz"), "Zyy"},
		{rankStrPtr("ZyG"), rankStrPtr("ZyV"), "ZyO"},
		{rankStrPtr("Zyz"), rankStrPtr("ZyzV"), "ZyzG"},
		{rankStrPtr("Zyt"), rankStrPtr("Zyv"), "Zyu"},
		{rankStrPtr("Zyx"), rankStrPtr("Zyy"), "ZyxV"},
		{rankStrPtr("a1"), rankStrPtr("a1V"), "a1G"},
		{rankStrPtr("Zyy"), rankStrPtr("Zyz"), "ZyyV"},
		{rankStrPtr("Zyw"), rankStrPtr("Zyx"), "ZywV"},
		{rankStrPtr("a1G"), rankStrPtr("a1V"), "a1O"},
		{rankStrPtr("a2"), rankStrPtr("a3"), "a2V"},
		{rankStrPtr("ZyyV"), rankStrPtr("Zyz"), "Zyyl"},
		{rankStrPtr("ZywV"), rankStrPtr("Zyx"), "Zywl"},
		{rankStrPtr("Zyx"), rankStrPtr("ZyxV"), "ZyxG"},
		{rankStrPtr("a1O"), rankStrPtr("a1V"), "a1S"},
		{rankStrPtr("Zyz"), rankStrPtr("ZyzG"), "Zyz8"},
		{rankStrPtr("a1t"), rankStrPtr("a2"), "a1x"},
		{rankStrPtr("a2V"), rankStrPtr("a3"), "a2l"},
		{rankStrPtr("a2l"), rankStrPtr("a3"), "a2t"},
		{rankStrPtr("ZyV"), rankStrPtr("Zyl"), "Zyd"},
		{rankStrPtr("Zz"), rankStrPtr("ZzV"), "ZzG"},
		{rankStrPtr("a1"), rankStrPtr("a1G"), "a18"},
		{rankStrPtr("Zyw"), rankStrPtr("ZywV"), "ZywG"},
		{rankStrPtr("ZyyV"), rankStrPtr("Zyyl"), "Zyyd"},
		{rankStrPtr("Zyd"), rankStrPtr("Zyl"), "Zyh"},
		{rankStrPtr("a1l"), rankStrPtr("a1t"), "a1p"},
		{rankStrPtr("ZyvV"), rankStrPtr("Zyw"), "Zyvl"},
		{rankStrPtr("ZyG"), rankStrPtr("ZyO"), "ZyK"},
		{rankStrPtr("Zyd"), rankStrPtr("Zyh"), "Zyf"},
		{rankStrPtr("a1V"), rankStrPtr("a1l"), "a1d"},
		{rankStrPtr("Zyh"), rankStrPtr("Zyl"), "Zyj"},
		{nil, rankStrPtr("Zx"), "Zw"},
		{rankStrPtr("a1G"), rankStrPtr("a1O"), "a1K"},
		{rankStrPtr("ZyvV"), rankStrPtr("Zyvl"), "Zyvd"},
		{rankStrPtr("a1x"), rankStrPtr("a2"), "a1z"},
		{rankStrPtr("Zyl"), rankStrPtr("Zyp"), "Zyn"},
		{rankStrPtr("a2l"), rankStrPtr("a2t"), "a2p"},
		{rankStrPtr("ZywV"), rankStrPtr("Zywl"), "Zywd"},
		{rankStrPtr("Zyn"), rankStrPtr("Zyp"), "Zyo"},
		{rankStrPtr("Zyx"), rankStrPtr("ZyxG"), "Zyx8"},
		{rankStrPtr("Zyn"), rankStrPtr("Zyo"), "ZynV"},
		{rankStrPtr("ZywV"), rankStrPtr("Zywd"), "ZywZ"},
		{rankStrPtr("a1"), rankStrPtr("a18"), "a14"},
		{rankStrPtr("ZyxG"), rankStrPtr("ZyxV"), "ZyxO"},
		{rankStrPtr("a18"), rankStrPtr("a1G"), "a1C"},
		{rankStrPtr("a0"), rankStrPtr("a0V"), "a0G"},
		{rankStrPtr("a0l"), rankStrPtr("a1"), "a0t"},
		{rankStrPtr("a2"), rankStrPtr("a2V"), "a2G"},
		{rankStrPtr("a1G"), rankStrPtr("a1K"), "a1I"},
		{rankStrPtr("Zyw"), rankStrPtr("ZywG"), "Zyw8"},
		{rankStrPtr("a1C"), rankStrPtr("a1G"), "a1E"},
		{rankStrPtr("ZyV"), rankStrPtr("Zyd"), "ZyZ"},
		{rankStrPtr("ZzG"), rankStrPtr("ZzV"), "ZzO"},
		{rankStrPtr("Zyu"), rankStrPtr("Zyv"), "ZyuV"},
		{rankStrPtr("ZyxG"), rankStrPtr("ZyxO"), "ZyxK"},
		{rankStrPtr("Zx"), rankStrPtr("Zy"), "ZxV"},
		{rankStrPtr("a2l"), rankStrPtr("a2p"), "a2n"},
		{rankStrPtr("Zyyd"), rankStrPtr("Zyyl"), "Zyyh"},
		{rankStrPtr("a1O"), rankStrPtr("a1S"), "a1Q"},
		{rankStrPtr("a1S"), rankStrPtr("a1V"), "a1U"},
		{rankStrPtr("ZyxV"), rankStrPtr("Zyy"), "Zyxl"},
		{rankStrPtr("a1G"), rankStrPtr("a1I"), "a1H"},
		{rankStrPtr("Zz"), rankStrPtr("ZzG"), "Zz8"},
		{rankStrPtr("ZxV"), rankStrPtr("Zy"), "Zxl"},
		{rankStrPtr("a2V"), rankStrPtr("a2l"), "a2d"},
		{rankStrPtr("Zyj"), rankStrPtr("Zyl"), "Zyk"},
		{nil, rankStrPtr("Zw"), "Zv"},
		{rankStrPtr("Zywd"), rankStrPtr("Zywl"), "Zywh"},
		{rankStrPtr("Zywh"), rankStrPtr("Zywl"), "Zywj"},
		{rankStrPtr("ZyV"), rankStrPtr("ZyZ"), "ZyX"},
		{rankStrPtr("ZywZ"), rankStrPtr("Zywd"), "Zywb"},
		{rankStrPtr("ZyxO"), rankStrPtr("ZyxV"), "ZyxS"},
		{rankStrPtr("Zyz8"), rankStrPtr("ZyzG"), "ZyzC"},
		{rankStrPtr("a1K"), rankStrPtr("a1O"), "a1M"},
		{rankStrPtr("Zyyl"), rankStrPtr("Zyz"), "Zyyt"},
		{nil, rankStrPtr("Zv"), "Zu"},
		{rankStrPtr("a1V"), rankStrPtr("a1d"), "a1Z"},
		{rankStrPtr("Zu"), rankStrPtr("Zv"), "ZuV"},
		{rankStrPtr("Zz"), rankStrPtr("Zz8"), "Zz4"},
		{rankStrPtr("ZuV"), rankStrPtr("Zv"), "Zul"},
		{rankStrPtr("ZywZ"), rankStrPtr("Zywb"), "Zywa"},
		{rankStrPtr("ZywG"), rankStrPtr("ZywV"), "ZywO"},
		{rankStrPtr("ZxV"), rankStrPtr("Zxl"), "Zxd"},
		{rankStrPtr("ZyV"), rankStrPtr("ZyX"), "ZyW"},
		{rankStrPtr("Zyw"), rankStrPtr("Zyw8"), "Zyw4"},
		{rankStrPtr("a2p"), rankStrPtr("a2t"), "a2r"},
		{rankStrPtr("ZyzC"), rankStrPtr("ZyzG"), "ZyzE"},
		{rankStrPtr("a1t"), rankStrPtr("a1x"), "a1v"},
		{rankStrPtr("Zywj"), rankStrPtr("Zywl"), "Zywk"},
		{rankStrPtr("a1t"), rankStrPtr("a1v"), "a1u"},
		{rankStrPtr("Zxd"), rankStrPtr("Zxl"), "Zxh"},
		{rankStrPtr("a1K"), rankStrPtr("a1M"), "a1L"},
		{rankStrPtr("Zyx8"), rankStrPtr("ZyxG"), "ZyxC"},
		{rankStrPtr("Zyx8"), rankStrPtr("ZyxC"), "ZyxA"},
		{rankStrPtr("Zyw"), rankStrPtr("Zyw4"), "Zyw2"},
		{rankStrPtr("a1M"), rankStrPtr("a1O"), "a1N"},
		{rankStrPtr("a1z"), rankStrPtr("a2"), "a1zV"},
		{rankStrPtr("Zyw2"), rankStrPtr("Zyw4"), "Zyw3"},
		{rankStrPtr("ZyzV"), rankStrPtr("Zz"), "Zyzl"},
		{rankStrPtr("Zyj"), rankStrPtr("Zyk"), "ZyjV"},
		{rankStrPtr("Zz8"), rankStrPtr("ZzG"), "ZzC"},
		{rankStrPtr("ZyxV"), rankStrPtr("Zyxl"), "Zyxd"},
		{rankStrPtr("Zyyt"), rankStrPtr("Zyz"), "Zyyx"},
		{rankStrPtr("Zul"), rankStrPtr("Zv"), "Zut"},
		{rankStrPtr("Zyw3"), rankStrPtr("Zyw4"), "Zyw3V"},
		{rankStrPtr("Zyw3"), rankStrPtr("Zyw3V"), "Zyw3G"},
		{rankStrPtr("a1V"), rankStrPtr("a1Z"), "a1X"},
		{rankStrPtr("Zyo"), rankStrPtr("Zyp"), "ZyoV"},
		{rankStrPtr("Zyj"), rankStrPtr("ZyjV"), "ZyjG"},
		{rankStrPtr("Zyyx"), rankStrPtr("Zyz"), "Zyyz"},
		{rankStrPtr("a1N"), rankStrPtr("a1O"), "a1NV"},
		{rankStrPtr("a1U"), rankStrPtr("a1V"), "a1UV"},
		{rankStrPtr("Zz8"), rankStrPtr("ZzC"), "ZzA"},
		{rankStrPtr("a1UV"), rankStrPtr("a1V"), "a1Ul"},
		{rankStrPtr("Zyd"), rankStrPtr("Zyf"), "Zye"},
		{rankStrPtr("a1Q"), rankStrPtr("a1S"), "a1R"},
		{rankStrPtr("ZyK"), rankStrPtr("ZyO"), "ZyM"},
		{rankStrPtr("ZzV"), rankStrPtr("a0"), "Zzl"},
		{rankStrPtr("a1NV"), rankStrPtr("a1O"), "a1Nl"},
		{rankStrPtr("ZyX"), rankStrPtr("ZyZ"), "ZyY"},
		{rankStrPtr("Zyz8"), rankStrPtr("ZyzC"), "ZyzA"},
		{rankStrPtr("Zywl"), rankStrPtr("Zyx"), "Zywt"},
		{rankStrPtr("a1p"), rankStrPtr("a1t"), "a1r"},
		{rankStrPtr("Zz"), rankStrPtr("Zz4"), "Zz2"},
		{rankStrPtr("ZynV"), rankStrPtr("Zyo"), "Zynl"},
		{rankStrPtr("a1Z"), rankStrPtr("a1d"), "a1b"},
		{rankStrPtr("Zyvd"), rankStrPtr("Zyvl"), "Zyvh"},
		{rankStrPtr("a1u"), rankStrPtr("a1v"), "a1uV"},
		{rankStrPtr("a0"), rankStrPtr("a0G"), "a08"},
		{rankStrPtr("a1Z"), rankStrPtr("a1b"), "a1a"},
		{rankStrPtr("a1I"), rankStrPtr("a1K"), "a1J"},
		{rankStrPtr("Zul"), rankStrPtr("Zut"), "Zup"},
		{rankStrPtr("a1r"), rankStrPtr("a1t"), "a1s"},
		{rankStrPtr("a3"), nil, "a4"},
		{rankStrPtr("a1N"), rankStrPtr("a1NV"), "a1NG"},
		{rankStrPtr("Zyw2"), rankStrPtr("Zyw3"), "Zyw2V"},
		{rankStrPtr("Zyh"), rankStrPtr("Zyj"), "Zyi"},
		{rankStrPtr("Zyf"), rankStrPtr("Zyh"), "Zyg"},
		{rankStrPtr("ZyjV"), rankStrPtr("Zyk"), "Zyjl"},
		{rankStrPtr("Zyw8"), rankStrPtr("ZywG"), "ZywC"},
		{rankStrPtr("a1u"), rankStrPtr("a1uV"), "a1uG"},
		{rankStrPtr("ZywG"), rankStrPtr("ZywO"), "ZywK"},
		{rankStrPtr("a1C"), rankStrPtr("a1E"), "a1D"},
		{rankStrPtr("Zynl"), rankStrPtr("Zyo"), "Zynt"},
		{rankStrPtr("ZyvV"), rankStrPtr("Zyvd"), "ZyvZ"},
		{rankStrPtr("ZzG"), rankStrPtr("ZzO"), "ZzK"},
		{rankStrPtr("Zz2"), rankStrPtr("Zz4"), "Zz3"},
		{rankStrPtr("Zywl"), rankStrPtr("Zywt"), "Zywp"},
		{rankStrPtr("Zyx8"), rankStrPtr("ZyxA"), "Zyx9"},
		{rankStrPtr("Zywl"), rankStrPtr("Zywp"), "Zywn"},
		{rankStrPtr("ZyvZ"), rankStrPtr("Zyvd"), "Zyvb"},
		{rankStrPtr("ZyuV"), rankStrPtr("Zyv"), "Zyul"},
		{rankStrPtr("a1zV"), rankStrPtr("a2"), "a1zl"},
		{rankStrPtr("a1E"), rankStrPtr("a1G"), "a1F"},
		{rankStrPtr("Zyw3V"), rankStrPtr("Zyw4"), "Zyw3l"},
		{rankStrPtr("ZyY"), rankStrPtr("ZyZ"), "ZyYV"},
		{rankStrPtr("a0G"), rankStrPtr("a0V"), "a0O"},
		{rankStrPtr("a1UV"), rankStrPtr("a1Ul"), "a1Ud"},
		{rankStrPtr("Zyxl"), rankStrPtr("Zyy"), "Zyxt"},
		{rankStrPtr("a1C"), rankStrPtr("a1D"), "a1CV"},
		{rankStrPtr("Zu"), rankStrPtr("ZuV"), "ZuG"},
		{rankStrPtr("Zyw2V"), rankStrPtr("Zyw3"), "Zyw2l"},
		{rankStrPtr("Zyxl"), rankStrPtr("Zyxt"), "Zyxp"},
		{rankStrPtr("a3"), rankStrPtr("a4"), "a3V"},
		{rankStrPtr("a1u"), rankStrPtr("a1uG"), "a1u8"},
		{rankStrPtr("a1UV"), rankStrPtr("a1Ud"), "a1UZ"},
		{rankStrPtr("ZyjG"), rankStrPtr("ZyjV"), "ZyjO"},
		{rankStrPtr("a0O"), rankStrPtr("a0V"), "a0S"},
		{rankStrPtr("ZyxO"), rankStrPtr("ZyxS"), "ZyxQ"},
		{rankStrPtr("ZyxV"), rankStrPtr("Zyxd"), "ZyxZ"},
		{rankStrPtr("a3"), rankStrPtr("a3V"), "a3G"},
		{rankStrPtr("a2p"), rankStrPtr("a2r"), "a2q"},
		{rankStrPtr("a1zl"), rankStrPtr("a2"), "a1zt"},
		{rankStrPtr("ZuG"), rankStrPtr("ZuV"), "ZuO"},
		{rankStrPtr("a2n"), rankStrPtr("a2p"), "a2o"},
		{rankStrPtr("ZyYV"), rankStrPtr("ZyZ"), "ZyYl"},
		{rankStrPtr("a0S"), rankStrPtr("a0V"), "a0U"},
		{rankStrPtr("a1Q"), rankStrPtr("a1R"), "a1QV"},
		{rankStrPtr("a1u8"), rankStrPtr("a1uG"), "a1uC"},
		{rankStrPtr("a0U"), rankStrPtr("a0V"), "a0UV"},
		{rankStrPtr("ZywV"), rankStrPtr("ZywZ"), "ZywX"},
		{rankStrPtr("Zyw2"), rankStrPtr("Zyw2V"), "Zyw2G"},
		{rankStrPtr("a2p"), rankStrPtr("a2q"), "a2pV"},
		{rankStrPtr("a08"), rankStrPtr("a0G"), "a0C"},
		{rankStrPtr("a1E"), rankStrPtr("a1F"), "a1EV"},
		{rankStrPtr("a1H"), rankStrPtr("a1I"), "a1HV"},
		{rankStrPtr("Zynl"), rankStrPtr("Zynt"), "Zynp"},
		{rankStrPtr("ZywK"), rankStrPtr("ZywO"), "ZywM"},
		{rankStrPtr("a1D"), rankStrPtr("a1E"), "a1DV"},
		{rankStrPtr("a2o"), rankStrPtr("a2p"), "a2oV"},
		{rankStrPtr("a0C"), rankStrPtr("a0G"), "a0E"},
		{rankStrPtr("Zywl"), rankStrPtr("Zywn"), "Zywm"},
		{rankStrPtr("ZyxA"), rankStrPtr("ZyxC"), "ZyxB"},
		{rankStrPtr("a1uV"), rankStrPtr("a1v"), "a1ul"},
		{rankStrPtr("a1v"), rankStrPtr("a1x"), "a1w"},
		{rankStrPtr("a1J"), rankStrPtr("a1K"), "a1JV"},
		{rankStrPtr("Zyz"), rankStrPtr("Zyz8"), "Zyz4"},
		{rankStrPtr("ZyjV"), rankStrPtr("Zyjl"), "Zyjd"},
		{rankStrPtr("a2t"), rankStrPtr("a3"), "a2x"},
		{rankStrPtr("a0S"), rankStrPtr("a0U"), "a0T"},
		{rankStrPtr("Zyxd"), rankStrPtr("Zyxl"), "Zyxh"},
		{rankStrPtr("Zyyh"), rankStrPtr("Zyyl"), "Zyyj"},
		{rankStrPtr("Zyg"), rankStrPtr("Zyh"), "ZygV"},
		{rankStrPtr("a14"), rankStrPtr("a18"), "a16"},
		{rankStrPtr("a1zV"), rankStrPtr("a1zl"), "a1zd"},
		{rankStrPtr("a1zl"), rankStrPtr("a1zt"), "a1zp"},
		{rankStrPtr("Zyvd"), rankStrPtr("Zyvh"), "Zyvf"},
		{rankStrPtr("a1R"), rankStrPtr("a1S"), "a1RV"},
		{rankStrPtr("a1N"), rankStrPtr("a1NG"), "a1N8"},
		{rankStrPtr("Zxl"), rankStrPtr("Zy"), "Zxt"},
		{rankStrPtr("Zyw"), rankStrPtr("Zyw2"), "Zyw1"},
		{rankStrPtr("ZzC"), rankStrPtr("ZzG"), "ZzE"},
		{rankStrPtr("Zzl"), rankStrPtr("a0"), "Zzt"},
		{rankStrPtr("ZyxC"), rankStrPtr("ZyxG"), "ZyxE"},
		{rankStrPtr("ZyV"), rankStrPtr("ZyW"), "ZyVV"},
		{rankStrPtr("Zyz8"), rankStrPtr("ZyzA"), "Zyz9"},
		{rankStrPtr("ZyxQ"), rankStrPtr("ZyxS"), "ZyxR"},
		{rankStrPtr("Zywh"), rankStrPtr("Zywj"), "Zywi"},
		{rankStrPtr("ZyoV"), rankStrPtr("Zyp"), "Zyol"},
		{rankStrPtr("Zyz8"), rankStrPtr("Zyz9"), "Zyz8V"},
		{rankStrPtr("a1zt"), rankStrPtr("a2"), "a1zx"},
		{rankStrPtr("Zxh"), rankStrPtr("Zxl"), "Zxj"},
		{rankStrPtr("a1CV"), rankStrPtr("a1D"), "a1Cl"},
		{rankStrPtr("a1p"), rankStrPtr("a1r"), "a1q"},
		{rankStrPtr("ZyY"), rankStrPtr("ZyYV"), "ZyYG"},
		{rankStrPtr("a0S"), rankStrPtr("a0T"), "a0SV"},
		{rankStrPtr("a2V"), rankStrPtr("a2d"), "a2Z"},
		{rankStrPtr("a1Nl"), rankStrPtr("a1O"), "a1Nt"},
		{rankStrPtr("a1QV"), rankStrPtr("a1R"), "a1Ql"},
		{rankStrPtr("ZywK"), rankStrPtr("ZywM"), "ZywL"},
		{rankStrPtr("ZywZ"), rankStrPtr("Zywa"), "ZywZV"},
		{rankStrPtr("Zywn"), rankStrPtr("Zywp"), "Zywo"},
		{rankStrPtr("Zywd"), rankStrPtr("Zywh"), "Zywf"},
		{rankStrPtr("ZyxC"), rankStrPtr("ZyxE"), "ZyxD"},
		{rankStrPtr("a1d"), rankStrPtr("a1l"), "a1h"},
		{rankStrPtr("ZyYl"), rankStrPtr("ZyZ"), "ZyYt"},
		{rankStrPtr("a1zx"), rankStrPtr("a2"), "a1zz"},
		{rankStrPtr("ZyvV"), rankStrPtr("ZyvZ"), "ZyvX"},
		{rankStrPtr("a1v"), rankStrPtr("a1w"), "a1vV"},
		{rankStrPtr("a1N"), rankStrPtr("a1N8"), "a1N4"},
		{rankStrPtr("ZyzG"), rankStrPtr("ZyzV"), "ZyzO"},
		{rankStrPtr("a1Q"), rankStrPtr("a1QV"), "a1QG"},
		{rankStrPtr("ZyzG"), rankStrPtr("ZyzO"), "ZyzK"},
		{rankStrPtr("a2pV"), rankStrPtr("a2q"), "a2pl"},
		{rankStrPtr("a1v"), rankStrPtr("a1vV"), "a1vG"},
		{rankStrPtr("Zywm"), rankStrPtr("Zywn"), "ZywmV"},
		{rankStrPtr("Zyvb"), rankStrPtr("Zyvd"), "Zyvc"},
		{rankStrPtr("ZyV"), rankStrPtr("ZyVV"), "ZyVG"},
		{rankStrPtr("ZyO"), rankStrPtr("ZyV"), "ZyS"},
		{rankStrPtr("Zyf"), rankStrPtr("Zyg"), "ZyfV"},
		{rankStrPtr("a1S"), rankStrPtr("a1U"), "a1T"},
		{rankStrPtr("Zyw3V"), rankStrPtr("Zyw3l"), "Zyw3d"},
		{rankStrPtr("a1JV"), rankStrPtr("a1K"), "a1Jl"},
		{rankStrPtr("Zywi"), rankStrPtr("Zywj"), "ZywiV"},
		{rankStrPtr("a1"), rankStrPtr("a14"), "a12"},
		{rankStrPtr("Zyw2V"), rankStrPtr("Zyw2l"), "Zyw2d"},
		{rankStrPtr("a1L"), rankStrPtr("a1M"), "a1LV"},
		{rankStrPtr("ZzO"), rankStrPtr("ZzV"), "ZzS"},
		{rankStrPtr("a2d"), rankStrPtr("a2l"), "a2h"},
		{rankStrPtr("ZyuV"), rankStrPtr("Zyul"), "Zyud"},
		{rankStrPtr("a0U"), rankStrPtr("a0UV"), "a0UG"},
		{rankStrPtr("ZyyV"), rankStrPtr("Zyyd"), "ZyyZ"},
		{rankStrPtr("Zyv"), rankStrPtr("ZyvV"), "ZyvG"},
		{rankStrPtr("Zut"), rankStrPtr("Zv"), "Zux"},
		{rankStrPtr("a2pl"), rankStrPtr("a2q"), "a2pt"},
		{rankStrPtr("a1J"), rankStrPtr("a1JV"), "a1JG"},
		{rankStrPtr("a1T"), rankStrPtr("a1U"), "a1TV"},
		{rankStrPtr("ZyxB"), rankStrPtr("ZyxC"), "ZyxBV"},
		{rankStrPtr("a1zp"), rankStrPtr("a1zt"), "a1zr"},
		{rankStrPtr("a1p"), rankStrPtr("a1q"), "a1pV"},
		{rankStrPtr("a1ul"), rankStrPtr("a1v"), "a1ut"},
		{rankStrPtr("a1M"), rankStrPtr("a1N"), "a1MV"},
		{rankStrPtr("ZyzG"), rankStrPtr("ZyzK"), "ZyzI"},
		{rankStrPtr("a1w"), rankStrPtr("a1x"), "a1wV"},
		{rankStrPtr("a1EV"), rankStrPtr("a1F"), "a1El"},
		{rankStrPtr("a1Q"), rankStrPtr("a1QG"), "a1Q8"},
		{rankStrPtr("a1wV"), rankStrPtr("a1x"), "a1wl"},
		{rankStrPtr("ZuO"), rankStrPtr("ZuV"), "ZuS"},
	}
	for i, tc := range cases {
		got := generateKeyBetween(tc.a, tc.b)
		if got != tc.want {
			t.Fatalf("vector %d: generateKeyBetween(%v, %v) = %q, want %q", i, derefStr(tc.a), derefStr(tc.b), got, tc.want)
		}
		lo, hi := tc.a, tc.b
		if lo != nil && hi != nil && *lo > *hi {
			lo, hi = hi, lo
		}
		if lo != nil && got <= *lo {
			t.Fatalf("vector %d: key %q not > lower bound %q", i, got, *lo)
		}
		if hi != nil && got >= *hi {
			t.Fatalf("vector %d: key %q not < upper bound %q", i, got, *hi)
		}
	}
}

func derefStr(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// Random first/middle/last and tight-neighbor insertions must always produce
// unique, strictly ordered keys even across deep shared prefixes.
func TestKanbanRankGenerateKeyBetweenProperties(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewSource(20270101))
	keys := []string{}
	for i := 0; i < 20; i++ {
		var a *string
		if len(keys) > 0 {
			v := keys[len(keys)-1]
			a = &v
		}
		k := generateKeyBetween(a, nil)
		keys = append(keys, k)
	}
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		seen[k] = true
	}

	for step := 0; step < 10000; step++ {
		var idx int
		switch step % 5 {
		case 0:
			idx = 0 // insert at very top
		case 1:
			idx = len(keys) // append at very end
		default:
			idx = rng.Intn(len(keys) + 1)
		}
		var a, b *string
		if idx > 0 {
			v := keys[idx-1]
			a = &v
		}
		if idx < len(keys) {
			v := keys[idx]
			b = &v
		}
		k := generateKeyBetween(a, b)
		if seen[k] {
			t.Fatalf("step %d: duplicate key %q for (%v, %v)", step, k, derefStr(a), derefStr(b))
		}
		if a != nil && k <= *a {
			t.Fatalf("step %d: key %q <= lower %q", step, k, *a)
		}
		if b != nil && k >= *b {
			t.Fatalf("step %d: key %q >= upper %q", step, k, *b)
		}
		seen[k] = true
		keys = append(keys[:idx], append([]string{k}, keys[idx:]...)...)
	}

	// Adversarial near-equal long-prefix bounds: repeatedly bisect a tiny interval.
	a, b := "a0V", "a0W"
	for i := 0; i < 2000; i++ {
		k := generateKeyBetween(&a, &b)
		if k <= a || k >= b {
			t.Fatalf("tight interval iteration %d: %q not in (%q, %q)", i, k, a, b)
		}
		if i%2 == 0 {
			a = k
		} else {
			b = k
		}
	}
}

// 10,000 random-position fractional keys must sort in SQLite ORDER BY position
// COLLATE BINARY in exact generation/insertion order with no duplicate keys.
func TestKanbanRankSQLiteBinaryOrder10000(t *testing.T) {
	t.Parallel()

	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "rank.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE rank_keys (row_id INTEGER PRIMARY KEY, position TEXT NOT NULL COLLATE BINARY)`); err != nil {
		t.Fatalf("create table: %v", err)
	}

	rng := rand.New(rand.NewSource(42))
	positions := make([]string, 0, 10000)
	expectedOrder := make([]string, 0, 10000)
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	stmt, err := tx.Prepare(`INSERT INTO rank_keys (row_id, position) VALUES (?, ?)`)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	seen := make(map[string]struct{}, 10000)
	for i := 0; i < 10000; i++ {
		var idx int
		switch i % 7 {
		case 0:
			idx = 0
		case 1:
			idx = len(positions)
		default:
			idx = rng.Intn(len(positions) + 1)
		}
		var a, b *string
		if idx > 0 {
			v := positions[idx-1]
			a = &v
		}
		if idx < len(positions) {
			v := positions[idx]
			b = &v
		}
		k := generateKeyBetween(a, b)
		if _, dup := seen[k]; dup {
			t.Fatalf("duplicate position %q at insertion %d", k, i)
		}
		seen[k] = struct{}{}
		positions = append(positions, "")
		copy(positions[idx+1:], positions[idx:])
		positions[idx] = k
		expectedOrder = append(expectedOrder, "")
		copy(expectedOrder[idx+1:], expectedOrder[idx:])
		expectedOrder[idx] = k
		if _, err := stmt.Exec(i, k); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	if err := stmt.Close(); err != nil {
		t.Fatalf("close stmt: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	rows, err := db.Query(`SELECT position FROM rank_keys ORDER BY position COLLATE BINARY ASC`)
	if err != nil {
		t.Fatalf("query ordered: %v", err)
	}
	defer func() { _ = rows.Close() }()
	got := make([]string, 0, 10000)
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got = append(got, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows err: %v", err)
	}
	if len(got) != 10000 {
		t.Fatalf("got %d rows, want 10000", len(got))
	}
	for i := range got {
		if got[i] != expectedOrder[i] {
			t.Fatalf("position %d = %q, want %q", i, got[i], expectedOrder[i])
		}
	}
}
