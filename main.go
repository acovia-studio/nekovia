package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	log.SetFlags(log.LstdFlags)

	if err := execute(os.Args[1:]); err != nil {
		os.Exit(1)
	}
}

func execute(args []string) error {
	if len(args) == 0 {
		closeLog, err := setupLogging()
		if err != nil {
			log.Print(err)
			return err
		}
		defer closeLog()
	}

	if err := command(args); err != nil {
		log.Print(err)
		return err
	}

	return nil
}

func command(args []string) error {
	if len(args) == 0 {
		return run()
	}

	switch args[0] {
	case "init":
		if len(args) != 1 {
			return fmt.Errorf("usage: nekovia init")
		}

		if err := writeDefaultConfig(configFileName); err != nil {
			return err
		}

		log.Printf("created %s", configFileName)

		return nil
	default:
		return fmt.Errorf("unknown command %q (usage: nekovia [init])", args[0])
	}
}

func run() error {
	config, err := loadConfig(configFileName)
	if err != nil {
		return err
	}

	proxy, err := newProxy(config)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return proxy.run(ctx)
}
