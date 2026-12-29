// Команда holdfast-sim проганяє виміри M1 у симуляторі й записує таблиці CSV та
// графіки SVG. Той самий код і ті самі параметри дають ті самі файли.
//
//	go run ./cmd/holdfast-sim -out docs/results/m1
package main

import (
	"encoding/csv"
	"flag"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/sim"
)

func main() {
	log.SetFlags(0)
	out := flag.String("out", "docs/results/m1", "куди записати CSV і SVG")
	seeds := flag.Int("seeds", 1000, "seed у приймальному тесті та дослідах із втратою дисків")
	only := flag.String("only", "", "лише один вимір: acceptance, loss, latency, tdown або traffic")
	flag.Parse()
	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	r := report{*out}
	for _, m := range []struct {
		name string
		run  func()
	}{
		{"acceptance", func() { r.acceptance(*seeds) }},
		{"loss", func() { r.loss(*seeds) }},
		{"latency", func() { r.latency(max(*seeds/10, 1)) }},
		{"tdown", func() { r.repairCost(max(*seeds/40, 1)) }},
		{"traffic", r.traffic},
	} {
		if *only == "" || *only == m.name {
			m.run()
		}
	}
}

type report struct{ dir string }

// each виконує run для seed від 0 до n-1 паралельно й повертає результати за
// порядком.
func each[T any](n int, run func(seed uint64) (T, error)) []T {
	out := make([]T, n)
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range next {
				v, err := run(uint64(i))
				if err != nil {
					log.Fatalf("seed %d: %v", i, err)
				}
				out[i] = v
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
	return out
}

func (r report) write(name string, data []byte) {
	path := filepath.Join(r.dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Println(path)
}

func (r report) table(name string, rows [][]string) {
	f, err := os.Create(filepath.Join(r.dir, name))
	if err != nil {
		log.Fatal(err)
	}
	if err := csv.NewWriter(f).WriteAll(rows); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
	fmt.Println(f.Name())
}

func num(v float64, digits int) string { return strconv.FormatFloat(v, 'f', digits, 64) }

// comma це число для графіка, з десятковою комою.
func comma(v float64) string { return strings.Replace(num(v, 1), ".", ",", 1) }

func ticks(max, step float64, unit string) (out []tick) {
	for v := 0.0; v <= max+step/1000; v += step {
		out = append(out, tick{v, num(v, 0) + unit})
	}
	return out
}

// quantile повертає значення з відсортованого списку.
func quantile[T any](sorted []T, q float64) T {
	return sorted[min(int(q*float64(len(sorted))), len(sorted)-1)]
}

func (r report) acceptance(seeds int) {
	failed := 0
	results := each(seeds, func(seed uint64) (sim.AcceptanceResult, error) { return sim.Acceptance(seed), nil })
	var ok []sim.AcceptanceResult
	rows := [][]string{{"seed", "ok", "repaired_s"}}
	for _, res := range results {
		if res.Err != nil {
			failed++
			fmt.Println("FAIL", res.Err)
		} else {
			ok = append(ok, res)
		}
		rows = append(rows, []string{fmt.Sprint(res.Seed), fmt.Sprint(res.Err == nil), num(res.Repaired.Seconds(), 1)})
	}
	r.table("acceptance.csv", rows)
	fmt.Printf("acceptance: %d of %d seeds failed\n", failed, seeds)

	var low, mid, high [][2]float64
	rows = [][]string{{"minute", "min", "median", "max"}}
	for m := range ok[0].Copies {
		var at []int
		for _, res := range ok {
			at = append(at, res.Copies[m])
		}
		slices.Sort(at)
		lo, md, hi := at[0], quantile(at, 0.5), at[len(at)-1]
		x := float64(m)
		low, mid, high = append(low, [2]float64{x, float64(lo)}), append(mid, [2]float64{x, float64(md)}), append(high, [2]float64{x, float64(hi)})
		rows = append(rows, []string{fmt.Sprint(m), fmt.Sprint(lo), fmt.Sprint(md), fmt.Sprint(hi)})
	}
	r.table("copies.csv", rows)
	last := float64(len(ok[0].Copies) - 1)
	c := chart{title: "Після втрати двох дисків копії відновлюються самі",
		subtitle: fmt.Sprintf("Повні копії простору після одночасної втрати двох дисків із трьох, %d seed", len(ok)),
		xLabel:   "Хвилини від втрати дисків", yLabel: "Повні копії",
		xMax: last, yMax: 4, xTicks: ticks(last, 3, ""), yTicks: ticks(4, 1, "")}
	c.band(blue, low, high)
	c.reference(10, "T_down, 10 хв")
	c.line(blue, mid, true)
	c.legend(entry{blue, "Медіана, смуга від найменшого до найбільшого"})
	r.write("copies.svg", []byte(c.render()))
}

func (r report) loss(seeds int) {
	type cell struct {
		w     uint64
		disks int
		away  bool
		net   float64
		keep  bool
	}
	share := func(c cell) float64 {
		lost := 0
		for _, res := range each(seeds, func(seed uint64) (sim.LossResult, error) {
			res := sim.SimultaneousLoss(seed, sim.LossOptions{W: c.w, Disks: c.disks, Loss: c.net, ThirdAway: c.away, KeepOwner: c.keep})
			return res, res.Err
		}) {
			if res.Lost {
				lost++
			}
		}
		return 100 * float64(lost) / float64(seeds)
	}
	rows := [][]string{{"w", "disks_lost", "third_host_away", "network_loss", "author_online", "lost_percent"}}
	add := func(c cell, v float64) {
		rows = append(rows, []string{fmt.Sprint(c.w), fmt.Sprint(c.disks), fmt.Sprint(c.away), num(c.net, 2), fmt.Sprint(c.keep), num(v, 1)})
	}
	levels := []float64{0, 0.05, 0.1, 0.2, 0.3}
	curves := map[uint64][][2]float64{}
	top := 5.0
	for _, w := range []uint64{2, 3} {
		for _, l := range levels {
			c := cell{w, 2, false, l, false}
			v := share(c)
			add(c, v)
			curves[w] = append(curves[w], [2]float64{l * 100, v})
			top = max(top, v)
		}
	}
	for _, c := range []cell{
		{2, 1, true, 0.05, false}, {3, 1, true, 0.05, false},
		{2, 2, true, 0.05, false}, {3, 2, true, 0.05, false},
		{2, 2, true, 0.05, true}, {3, 2, true, 0.05, true},
		{2, 3, false, 0.05, false}, {3, 3, false, 0.05, false},
	} {
		add(c, share(c))
	}
	r.table("loss.csv", rows)
	step := 5.0
	if top > 25 {
		step = 10
	}
	top = step * float64(int(top/step)+1)
	c := chart{title: "Два диски одразу після «збережено»: W = 2 інколи втрачає запис",
		subtitle: fmt.Sprintf("Третій хост працює, автор запису теж зник. %d seed на точку", seeds),
		xLabel:   "Частка повідомлень, які губить мережа", yLabel: "Прогони, де збережений запис зник",
		xMin: 0, xMax: 30, yMax: top, xTicks: ticks(30, 10, "%"), yTicks: ticks(top, step, "%")}
	c.line(orange, curves[2], false)
	c.line(blue, curves[3], false)
	for _, p := range curves[2] {
		c.dot(orange, p[0], p[1])
	}
	for _, p := range curves[3] {
		c.dot(blue, p[0], p[1])
	}
	end := curves[2][len(levels)-1]
	c.text(c.x(end[0])-4, c.y(end[1])-12, "end", ink, 12, comma(end[1])+"%")
	end = curves[3][len(levels)-1]
	c.text(c.x(end[0])-4, c.y(end[1])-12, "end", ink, 12, comma(end[1])+"%")
	c.legend(entry{orange, "W = 2 (типово)"}, entry{blue, "W = 3"})
	r.write("loss.svg", []byte(c.render()))
}

func (r report) latency(seeds int) {
	rows := [][]string{{"w", "one_host_away", "writes", "p50_ms", "p90_ms", "p99_ms", "max_ms"}}
	c := chart{title: "Поки один хост вимкнено, W = 3 спершу чекає на заміну",
		subtitle: fmt.Sprintf("Час від запису до «збережено» за 5 хв без одного активного хоста, %d seed", seeds),
		xLabel:   "Час запису, логарифмічна шкала", yLabel: "Частка записів, збережених за цей час",
		logX: true, xMin: 0.05, xMax: 100, yMax: 100,
		xTicks: []tick{{0.1, "0,1 с"}, {1, "1 с"}, {10, "10 с"}, {60, "60 с"}}, yTicks: ticks(100, 25, "%")}
	for _, away := range []bool{false, true} {
		for _, w := range []uint64{2, 3} {
			var all []time.Duration
			for _, l := range each(seeds, func(seed uint64) ([]time.Duration, error) { return sim.WriteLatency(seed, w, away) }) {
				all = append(all, l...)
			}
			slices.Sort(all)
			ms := func(q float64) string { return num(float64(quantile(all, q))/1e6, 0) }
			rows = append(rows, []string{fmt.Sprint(w), fmt.Sprint(away), fmt.Sprint(len(all)), ms(0.5), ms(0.9), ms(0.99), ms(1)})
			if !away {
				continue
			}
			var points [][2]float64
			for i := 0; i <= 200; i++ {
				q := float64(i) / 200
				points = append(points, [2]float64{max(quantile(all, q).Seconds(), c.xMin), q * 100})
			}
			c.line(map[uint64]string{2: orange, 3: blue}[w], points, false)
		}
	}
	c.legend(entry{orange, "W = 2 (типово)"}, entry{blue, "W = 3"})
	r.table("latency.csv", rows)
	r.write("latency.svg", []byte(c.render()))
}

func (r report) repairCost(seeds int) {
	downs := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute}
	rows := [][]string{{"t_down_min", "copies_sent_per_day"}}
	var means []float64
	for _, d := range downs {
		sum := 0.0
		for _, v := range each(seeds, func(seed uint64) (float64, error) { return sim.RepairCost(seed, d) }) {
			sum += v
		}
		means = append(means, sum/float64(seeds))
		rows = append(rows, []string{num(d.Minutes(), 0), num(sum/float64(seeds), 2)})
	}
	r.table("tdown.csv", rows)
	top := slices.Max(means)
	step := 1.0
	for top/step > 6 {
		step *= 2
	}
	top *= 1.1 // місце для підпису над найвищим стовпчиком
	top = step * float64(int(top/step)+1)
	c := chart{title: "T_down 10 хвилин прибирає майже все зайве копіювання",
		subtitle: fmt.Sprintf("6 хостів, кожен вимикається раз на 4 год у середньому на 3 хв. Середнє за %d seed", seeds),
		xLabel:   "T_down", yLabel: "Обсягів простору на добу, переданих для копіювання",
		xMax: float64(len(downs)), yMax: top, yTicks: ticks(top, step, "")}
	for i, d := range downs {
		at := float64(i) + 0.5
		c.xTicks = append(c.xTicks, tick{at, num(d.Minutes(), 0) + " хв"})
		c.column(blue, c.x(at)-12, 24, means[i], comma(means[i]))
	}
	r.write("tdown.svg", []byte(c.render()))
}

func (r report) traffic() {
	res, err := sim.MeasureTraffic(1)
	if err != nil {
		log.Fatal(err)
	}
	rows := [][]string{{"message", "idle_hour_bytes", "hundred_1k_writes_bytes"}}
	for _, k := range slices.Sorted(maps.Keys(res.Writes)) {
		rows = append(rows, []string{k, fmt.Sprint(res.Idle[k]), fmt.Sprint(res.Writes[k])})
	}
	r.table("traffic.csv", rows)
}
