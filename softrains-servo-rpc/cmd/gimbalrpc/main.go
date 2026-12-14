package main

import (
	"flag"
	"log"
	"os"
	"os/signal"
	"softrains-servo-rpc/internal/config"
	"softrains-servo-rpc/internal/controller"
	"softrains-servo-rpc/internal/gpio"
	"softrains-servo-rpc/internal/rpcserver"
	"softrains-servo-rpc/internal/speech"
	"strings"
	"syscall"
	"time"

	"softrains-servo-rpc/internal/rag"

	"github.com/sirupsen/logrus"
)

func main() {

	configPath := flag.String("config", "config.json", "Path to connector configuration file")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("failed to load config: %v", err)
	}

	logger := logrus.New()
	logger.SetLevel(logrus.DebugLevel) // todo: get from config
	logger.SetFormatter(&logrus.TextFormatter{FullTimestamp: true})

	// initialize local RAG engine
	ragEngine, err := rag.NewEngine(cfg.RAG.IndexPath, logger)
	if err != nil {
		logger.Fatalf("failed to initialize RAG engine: %v", err)
	}
	defer func() {
		if err := ragEngine.Close(); err != nil {
			logger.Errorf("failed to close RAG engine: %v", err)
		}
	}()

	// Select the board backend from config.
	var board gpio.Board
	switch strings.ToLower(strings.TrimSpace(cfg.Board)) {
	case "raspberry":
		board, err = gpio.NewRaspberryPiBoard(logger)
	case "orange":
		board, err = gpio.NewOrangePiBoard(logger)
	default:
		logger.Fatalf("unsupported board type %q (supported: raspberry, orange)", cfg.Board)
	}
	if err != nil {
		logger.Fatalf("failed to initialize GPIO board: %v", err)
	}
	defer board.Close()

	// 1. Load the Vosk speech model synchronously FIRST while servos and external RPC are idle
	//    to prevent simultaneous CPU + motor + USB camera power spikes during startup.
	speechRecognizer, err := speech.NewSpeechRecognizer(board, cfg, logger, ragEngine)
	var sharedTalker *speech.Aawaz
	if err != nil {
		logger.Errorf("failed to initialize speech recognition: %v", err)
		sharedTalker = speech.NewAawaz(logger, cfg.SpeakCommand)
	} else {
		defer speechRecognizer.Close()
		sharedTalker = speechRecognizer.Talker()
	}

	// Brief settle pause after heavy speech model allocation before moving servos.
	time.Sleep(500 * time.Millisecond)

	// 2. Start controller (runs startup LED test and servo sweep while CPU is idle).
	ctrl, err := controller.New(cfg, board, logger)
	if err != nil {
		logger.Fatalf("failed to initialize controller: %v", err)
	}

	// 3. Start the speech recognition microphone loop.
	if speechRecognizer != nil {
		go func() {
			err := speechRecognizer.StartSpeechRecognition()
			if err != nil {
				logger.Errorf("failed to start speech recognition: %v", err)
			}
		}()
	}

	// 4. Open and start the RPC server LAST so external RPC requests are blocked
	//    until the speech model is loaded and hardware initialization has completed.
	srv, err := rpcserver.New(cfg, ctrl, logger, ragEngine, sharedTalker)
	if err != nil {
		logger.Fatalf("failed to initialize rpc server: %v", err)
	}
	go func() {
		if serveErr := srv.Serve(); serveErr != nil {
			logger.Infof("rpc server stopped: %v", serveErr)
		}
	}()
	logger.Infof("gimbal rpc listening on %s", cfg.ListenAddress)

	// Wait for termination signal to gracefully shutdown the server.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh

	logger.Infoln("shutdown requested")
	_ = srv.Close()
}
