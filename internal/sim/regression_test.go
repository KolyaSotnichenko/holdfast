package sim

import (
	"testing"
	"testing/cryptotest"
)

// Кожен збій, знайдений симуляцією, лишається тут зі своїм seed.
func TestRegressions(t *testing.T) {
	for _, r := range []struct {
		seed uint64
		run  func(uint64) error
		why  string
	}{
		{984, acceptance, "genesis і hosts повторювалися за різними розкладами, і жоден хост не отримав їх разом"},
		{16, acceptance, "клієнт переставав повторювати, коли hosts підтвердили всі, а genesis ще ні"},
		{30, chaos, "те саме"},
		{226, chaos, "пул змінився під час перевірки перед видаленням, і копію видалили за старим пулом"},
		{258, chaos, "те саме"},
		{298, chaos, "те саме"},
		{365, chaos, "те саме"},
		{178, chaos, "після перезапуску власник не повідомляв старий пул про новий, і мережа розділилася"},
		{863, chaos, "те саме, знайдено нічним прогоном"},
		{0, privateChaos, "повернутий учасник знав лише старих хостів, а вони йому відмовляли"},
		{13, privateChaos, "старий ключ здавався чистим, хоча відкликаний діставав його з новішого"},
	} {
		cryptotest.SetGlobalRandom(t, r.seed)
		if err := r.run(r.seed); err != nil {
			t.Errorf("%s: %v", r.why, err)
		}
	}
}

func acceptance(seed uint64) error   { return Acceptance(seed).Err }
func chaos(seed uint64) error        { return Chaos(seed).Err }
func privateChaos(seed uint64) error { return PrivateChaos(seed).Err }
