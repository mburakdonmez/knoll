// Command enginectl drives the builtin engine outside of knoll serve, for
// development and for proving it on real machines.
//
//	enginectl -home DIR [-name NAME] info|install|use|start|stop|remove|host
//
// Ctrl-C during a long action cancels it.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
)

func main() {
	var o engine.Options
	var res model.EngineResources
	flag.StringVar(&o.Home, "home", os.Getenv("KNOLL_HOME"), "Knoll home")
	flag.StringVar(&o.Name, "name", "", "service, socket and WSL distribution name")
	flag.StringVar(&o.Instance, "instance", "", "Lima instance name")
	flag.StringVar(&o.Subnet, "subnet", "", "engine /16")
	flag.StringVar(&o.Bridge, "bridge", "", "bridge name")
	flag.StringVar(&o.Group, "group", "", "group that may use the Docker socket (Linux)")
	flag.IntVar(&o.Port, "port", 0, "Docker API port (Windows)")
	flag.IntVar(&res.CPUs, "cpus", 0, "VM CPUs (macOS)")
	flag.IntVar(&res.MemoryMB, "memory", 0, "VM memory in MB (macOS)")
	flag.IntVar(&res.DiskGB, "disk", 0, "VM disk in GB (macOS)")
	flag.Parse()
	if o.Home == "" || flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: enginectl -home DIR [flags] info|install|use|start|stop|remove|host")
		os.Exit(2)
	}
	m := engine.New(o)
	ctx := context.Background()
	switch act := flag.Arg(0); act {
	case "info":
		show(m.Info(ctx))
	case "host":
		h, err := m.DockerHost(ctx)
		if err != nil {
			fail(err)
		}
		fmt.Println(h)
		if tp, ok := m.(engine.TLSProvider); ok && tp.TLSDir() != "" {
			fmt.Println("tls:", tp.TLSDir())
		}
	default:
		start := time.Now()
		req := model.EngineActionRequest{Action: act}
		if res != (model.EngineResources{}) {
			req.Resources = &res
		}
		if err := m.Do(ctx, req); err != nil {
			fail(err)
		}
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt)
		go func() {
			<-sig
			fmt.Printf("%6.1fs cancel\n", time.Since(start).Seconds())
			if err := m.Do(ctx, model.EngineActionRequest{Action: model.EngineActionCancel}); err != nil {
				fmt.Fprintln(os.Stderr, "cancel:", err)
			}
		}()
		last := ""
		for {
			e := m.Info(ctx)
			busy := e.Status == model.EngineInstalling || e.Status == model.EngineStarting || e.Status == model.EngineStopping
			if busy && e.Progress != nil {
				p := e.Progress
				line := fmt.Sprintf("%s %.0f%% %d/%d MB %.1f MB/s eta %ds [%s]", e.Status, p.Percent,
					p.BytesDone>>20, p.BytesTotal>>20, float64(p.BytesPerSec)/(1<<20), p.EtaSec, p.Step)
				if line != last {
					fmt.Printf("%6.1fs %s\n", time.Since(start).Seconds(), line)
					last = line
				}
			}
			if !busy {
				fmt.Printf("%6.1fs done\n", time.Since(start).Seconds())
				show(e)
				if e.Status == model.EngineError {
					os.Exit(1)
				}
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func show(e model.Engine) {
	b, _ := json.MarshalIndent(e, "", "  ")
	fmt.Println(string(b))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
