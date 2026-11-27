package agent

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

type NeuralProxyConfig struct {
	Endpoint    string        `yaml:"endpoint"`
	CallTimeout time.Duration `yaml:"callTimeout"`
}

type LLMStageConfig struct {
	KeyFile   string `yaml:"keyFile"`
	Provider  string `yaml:"provider"`
	Model     string `yaml:"model"`
	Reasoning string `yaml:"reasoning"`
	MaxTokens int32  `yaml:"maxTokens"`
	Key       string `yaml:"key"`
}

func openNeuralProxyConnection(config *NeuralProxyConfig) (*grpc.ClientConn, error) {
	if config == nil {
		return nil, errors.New("neuralProxy is required for enabled LLM stages")
	}
	address := strings.TrimSpace(config.Endpoint)
	host, port, err := net.SplitHostPort(address)
	portNumber, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || strings.ContainsAny(host, "/ ?#@") || portErr != nil || portNumber == 0 {
		return nil, errors.New("neuralProxy.endpoint must be a host and port")
	}
	if config.CallTimeout < 0 {
		return nil, errors.New("neuralProxy.callTimeout cannot be negative")
	}

	// The endpoint is the deployment's trusted internal gRPC address.
	connection, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("initializing NeuralProxy connection: %w", err)
	}
	return connection, nil
}
