// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hetznerrobot

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ofzhur/ump/internal/provider"
)

// catalogTTL is how long a Provider keeps Robot's product catalog, and a
// refusal of it, before it asks again: Robot allows 200 requests an hour,
// and the catalog changes seldom.
var catalogTTL = 6 * time.Hour

// catalogRetry is how long another failure to fetch the catalog (a rate
// limit, a server error, no network) is kept, so that the servers of a
// fleet asked one after another do not each ask Robot again. A catalog
// fetched before is used meanwhile.
var catalogRetry = time.Minute

// catalogFetchTimeout bounds a fetch of the catalog, which goes on when
// the caller that started it gives up: callers without a deadline, and an
// HTTP client without a timeout, do not wait for ever.
var catalogFetchTimeout = 2 * time.Minute

// now is the clock of the catalog and reverse DNS caches; tests replace
// it.
var now = time.Now

// Product is one product of Robot's server catalog (GET
// /order/server/product): its ID ("AX41-NVMe"), its name ("Dedicated
// Server AX41-NVMe") and its description, a line per component ("AMD
// Ryzen 5 3600 Hexa-Core", "64 GB DDR4 RAM", "2 x 512 GB NVMe SSD").
type Product struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description []string `json:"description"`
}

// ListProducts returns Robot's catalog of dedicated servers to order.
func (c *Client) ListProducts(ctx context.Context) ([]Product, error) {
	var raw []struct {
		Product Product `json:"product"`
	}
	if err := c.get(ctx, "/order/server/product", &raw); err != nil {
		return nil, err
	}
	out := make([]Product, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.Product)
	}
	return out, nil
}

// catalogCache is the product catalog as a Provider last fetched it, by
// the normalized ID and name of each product (productKey), or why it has
// none; valid until until. One fetch runs at a time, and the callers at
// the same time wait for it; fetching is closed when it ends.
type catalogCache struct {
	mu       sync.Mutex
	products map[string]Product
	err      error
	until    time.Time
	fetching chan struct{}
}

// products returns the catalog, from the cache while it is valid. A
// refusal of the catalog (HTTP 401, 403 other than the rate limit, 404)
// is kept as ErrHardwareUnknown for catalogTTL; another failure is kept
// for catalogRetry, during which the catalog fetched before, if any, is
// returned in its place. The fetch does not end with the context of the
// caller that started it: each caller waits for it only as long as its
// own context lets it, and one that leaves early leaves the fetch to the
// others.
func (p *Provider) products(ctx context.Context) (map[string]Product, error) {
	c := &p.catalog
	c.mu.Lock()
	if now().Before(c.until) {
		defer c.mu.Unlock()
		return c.products, c.err
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return nil, fmt.Errorf("%s: product catalog: %w", TypeName, err)
	}
	done := c.fetching
	if done == nil {
		done = make(chan struct{})
		c.fetching = done
		go p.fetchCatalog(context.WithoutCancel(ctx), done)
	}
	c.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		return nil, fmt.Errorf("%s: waiting for the product catalog: %w", TypeName, ctx.Err())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.products, c.err
}

// fetchCatalog asks Robot for the catalog, keeps the result in the cache
// (see products) and closes done.
func (p *Provider) fetchCatalog(ctx context.Context, done chan struct{}) {
	ctx, cancel := context.WithTimeout(ctx, catalogFetchTimeout)
	defer cancel()
	list, err := p.client.ListProducts(ctx)
	c := &p.catalog
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case err == nil:
		c.products, c.err, c.until = indexProducts(list), nil, now().Add(catalogTTL)
	case catalogRefused(err):
		c.products, c.until = nil, now().Add(catalogTTL)
		c.err = fmt.Errorf("%w: Robot refused its product catalog: %v", provider.ErrHardwareUnknown, err)
	case c.products != nil:
		// for now: the catalog fetched before serves until Robot is asked again
		c.err, c.until = nil, now().Add(catalogRetry)
	default:
		c.err, c.until = err, now().Add(catalogRetry)
	}
	c.fetching = nil
	close(done)
}

// catalogRefused reports whether Robot refused the catalog to these
// credentials, as opposed to failing for now.
func catalogRefused(err error) bool {
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) || apiErr.Code == "RATE_LIMIT_EXCEEDED" {
		return false
	}
	switch apiErr.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}

// indexProducts maps the products by their normalized IDs and names; an
// ID wins over another product's name.
func indexProducts(list []Product) map[string]Product {
	out := make(map[string]Product, 2*len(list))
	for _, pr := range list {
		if k := productKey(pr.ID); k != "" {
			out[k] = pr
		}
	}
	for _, pr := range list {
		name := strings.TrimSpace(pr.Name)
		if len(name) >= len(namePrefix) && strings.EqualFold(name[:len(namePrefix)], namePrefix) {
			name = name[len(namePrefix):]
		}
		if k := productKey(name); k != "" {
			if _, taken := out[k]; !taken {
				out[k] = pr
			}
		}
	}
	return out
}

// namePrefix starts the catalog's product names.
const namePrefix = "Dedicated Server "

// productKey normalizes a product's ID or name for comparison: lower
// case, without spaces and hyphens, so that the server listing's
// "AX41-NVMe" finds "AX41 NVMe" and "ax41nvme".
func productKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r == '-' || unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Hardware implements provider.HardwareReporter from Robot's product
// catalog (GET /order/server/product), asked at most once per catalogTTL
// per Provider: the description of the server's product (Machine.Product
// from the listing, else the server's own record) read for the CPU, the
// memory and the disks. A product the catalog does not list (a server
// bought at the server auction, a product no longer sold) and a catalog
// Robot refuses to the credentials give an error that is
// provider.ErrHardwareUnknown (errors.Is).
func (p *Provider) Hardware(ctx context.Context, m provider.Machine) (*provider.Hardware, error) {
	if _, err := p.number(m); err != nil {
		return nil, err
	}
	product := strings.TrimSpace(m.Product)
	if product == "" {
		s, err := p.server(ctx, m)
		if err != nil {
			return nil, err
		}
		product = s.Product
	}
	return p.hardware(ctx, product)
}

// hardware returns the hardware of a product from the catalog.
func (p *Provider) hardware(ctx context.Context, product string) (*provider.Hardware, error) {
	if productKey(product) == "" {
		return nil, fmt.Errorf("%w: Robot names no product for the server", provider.ErrHardwareUnknown)
	}
	products, err := p.products(ctx)
	if err != nil {
		return nil, err
	}
	pr, ok := products[productKey(product)]
	if !ok {
		return nil, fmt.Errorf("%w: Robot's product catalog does not list %s", provider.ErrHardwareUnknown, product)
	}
	hw := parseDescription(pr.Description)
	if hw.CPU.Model == "" && hw.CPU.Cores == 0 && hw.Memory == 0 && len(hw.Disks) == 0 {
		return nil, fmt.Errorf("%w: Robot's product catalog names no hardware for %s", provider.ErrHardwareUnknown, product)
	}
	// Hetzner's Ampere servers are the RX line
	hw.Arch = "amd64"
	if strings.HasPrefix(productKey(product), "rx") || strings.HasPrefix(productKey(pr.ID), "rx") ||
		strings.Contains(strings.ToLower(hw.CPU.Model), "ampere") {
		hw.Arch = "arm64"
	}
	return hw, nil
}

// hardwareSection is what Describe shows of the hardware.
func hardwareSection(hw *provider.Hardware) provider.Section {
	var model, cores, threads, memory any
	if hw.CPU.Model != "" {
		model = hw.CPU.Model
	}
	if hw.CPU.Cores > 0 {
		cores = hw.CPU.Cores
	}
	if hw.CPU.Threads > 0 {
		threads = hw.CPU.Threads
	}
	if hw.Memory > 0 {
		memory = hw.Memory
	}
	disks := make([]string, 0, len(hw.Disks))
	for _, d := range hw.Disks {
		disks = append(disks, d.String())
	}
	description := append([]string{}, hw.Description...)
	s := provider.Section{Name: "Hardware"}
	s.Add("cpu", model).Add("cores", cores).Add("threads", threads).Add("memory", memory).
		Add("disks", disks).Add("architecture", hw.Arch).Add("catalog", description)
	return s
}

// The patterns of the catalog's description lines.
var (
	// a size line: an optional count, a size in GB or TB, the rest
	// ("2 x 512 GB NVMe SSD", "64 GB DDR4 RAM", "1.92 TB NVMe SSD")
	sizeLine = regexp.MustCompile(`(?i)^(?:(\d+)\s*[x×]\s*)?(\d+(?:[.,]\d+)?)\s*(GB|TB)\b\s*(.*)$`)
	// what makes a size line memory
	memoryWord = regexp.MustCompile(`(?i)\b(?:ram|ddr\d*|ecc|memory|dimms?)\b`)
	// what makes a size line a disk, and the disk's type
	diskWord = regexp.MustCompile(`(?i)\b(?:nvme|ssd|hdd|hard\s*(?:drive|disk)s?|sata|sas|disks?|drives?)\b`)
	nvmeWord = regexp.MustCompile(`(?i)\bnvme\b`)
	ssdWord  = regexp.MustCompile(`(?i)\bssds?\b`)
	hddWord  = regexp.MustCompile(`(?i)\b(?:hdds?|hard\s*(?:drive|disk)s?)\b`)
	// what makes a line a CPU: a maker or a line of processors, or a core count
	cpuWord = regexp.MustCompile(`(?i)\b(?:intel|amd|ampere|xeon|ryzen|epyc|opteron|threadripper|altra)\b`)
	// a line about a graphics card is no CPU, whoever made it
	gpuWord = regexp.MustCompile(`(?i)\b(?:gpu|nvidia|geforce|radeon|quadro|rtx|gddr\d*)\b`)
	// the cores in words ("Hexa-Core") and in figures ("14-Core", "16 Cores", "80-core")
	coreWords = regexp.MustCompile(`(?i)\b(dual|quad|hexa|octa|deca|dodeca|hexadeca)[- ]?core\b`)
	coreCount = regexp.MustCompile(`(?i)\b(\d+)[- ]?cores?\b`)
	// the threads where the line states them ("32 Threads")
	threadCount = regexp.MustCompile(`(?i)\b(\d+)[- ]?threads?\b`)
	// processors: "2 x Intel Xeon ..."
	socketCount = regexp.MustCompile(`(?i)^(\d+)\s*[x×]\s*`)
)

var coresByWord = map[string]int{"dual": 2, "quad": 4, "hexa": 6, "octa": 8, "deca": 10, "dodeca": 12, "hexadeca": 16}

// trademarks are left out of CPU models.
var trademarks = strings.NewReplacer("®", "", "™", "", "(R)", "", "(r)", "", "(TM)", "", "(tm)", "", " ", " ")

// parseDescription reads a catalog product's description lines: the
// first line that names a processor is the CPU, the first size line
// about RAM the memory (1024-based), every size line about a drive a
// disk per drive (1000-based). Other lines are kept in Description only,
// like every line.
func parseDescription(lines []string) *provider.Hardware {
	hw := &provider.Hardware{Source: provider.HardwareFromCatalog}
	haveCPU, haveMemory := false, false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		hw.Description = append(hw.Description, line)
		clean := strings.Join(strings.Fields(trademarks.Replace(line)), " ")
		if count, size, unit, rest, ok := parseSizeLine(clean); ok {
			switch {
			case gpuWord.MatchString(rest):
				// a graphics card's memory
			case memoryWord.MatchString(rest):
				if !haveMemory {
					hw.Memory = provider.Bytes(math.Round(float64(count) * size * binaryUnit[unit]))
					haveMemory = true
				}
			case diskWord.MatchString(rest):
				d := provider.Disk{Size: provider.Bytes(math.Round(size * decimalUnit[unit])), Type: diskType(rest)}
				for i := 0; i < count; i++ {
					hw.Disks = append(hw.Disks, d)
				}
			}
			continue
		}
		if !haveCPU && !gpuWord.MatchString(clean) {
			if cpu, ok := parseCPU(clean); ok {
				hw.CPU, haveCPU = cpu, true
			}
		}
	}
	return hw
}

var (
	binaryUnit  = map[string]float64{"GB": 1 << 30, "TB": 1 << 40}
	decimalUnit = map[string]float64{"GB": 1e9, "TB": 1e12}
)

// parseSizeLine splits "2 x 512 GB NVMe SSD" into 2, 512, GB and "NVMe
// SSD"; the count is 1 when the line has none.
func parseSizeLine(line string) (count int, size float64, unit, rest string, ok bool) {
	m := sizeLine.FindStringSubmatch(line)
	if m == nil {
		return 0, 0, "", "", false
	}
	count = 1
	if m[1] != "" {
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 || n > 1000 {
			return 0, 0, "", "", false
		}
		count = n
	}
	size, err := strconv.ParseFloat(strings.Replace(m[2], ",", ".", 1), 64)
	if err != nil || size <= 0 {
		return 0, 0, "", "", false
	}
	return count, size, strings.ToUpper(m[3]), m[4], true
}

// diskType says nvme, ssd or hdd from the words of a disk line; empty
// when they do not tell ("SATA" alone).
func diskType(rest string) string {
	switch {
	case nvmeWord.MatchString(rest):
		return provider.DiskNVMe
	case ssdWord.MatchString(rest):
		return provider.DiskSSD
	case hddWord.MatchString(rest):
		return provider.DiskHDD
	}
	return ""
}

// parseCPU reads a processor line: "AMD Ryzen 5 3600 Hexa-Core" is the
// model AMD Ryzen 5 3600 with 6 cores. The model is the text before the
// core count (else the line); threads are read only where the line
// states them; "2 x" in front multiplies cores and threads.
func parseCPU(line string) (provider.CPU, bool) {
	sockets := 1
	if m := socketCount.FindStringSubmatch(line); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 && n <= 16 {
			sockets = n
			line = line[len(m[0]):]
		}
	}
	words, figures := coreWords.FindStringSubmatchIndex(line), coreCount.FindStringSubmatchIndex(line)
	if !cpuWord.MatchString(line) && words == nil && figures == nil {
		return provider.CPU{}, false
	}
	var cpu provider.CPU
	at := -1 // where the core count starts
	switch {
	case words != nil && (figures == nil || words[0] < figures[0]):
		cpu.Cores, at = coresByWord[strings.ToLower(line[words[2]:words[3]])], words[0]
	case figures != nil:
		if n, err := strconv.Atoi(line[figures[2]:figures[3]]); err == nil {
			cpu.Cores, at = n, figures[0]
		}
	}
	if m := threadCount.FindStringSubmatch(line); m != nil {
		cpu.Threads, _ = strconv.Atoi(m[1])
	}
	cpu.Model = line
	if at > 0 {
		cpu.Model = line[:at]
	}
	cpu.Model = strings.TrimRight(cpu.Model, " ,;:-(/")
	cpu.Cores *= sockets
	cpu.Threads *= sockets
	return cpu, true
}
