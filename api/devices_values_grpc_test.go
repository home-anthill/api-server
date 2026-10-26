package api

import (
	pb "api-server/api/grpc/device"
	"api-server/models"
	"context"
	"net"
	"testing"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type delayedDeviceServer struct{ pb.UnimplementedDeviceServer }

func (delayedDeviceServer) SetValues(ctx context.Context, _ *pb.SetValuesRequest) (*pb.SetValueResponse, error) {
	timer := time.NewTimer(1100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	case <-timer.C:
		return &pb.SetValueResponse{Status: "200"}, nil
	}
}

func TestControllerRPCAllowsMoreThanOneSecondAndHonorsCancellation(t *testing.T) {
	t.Setenv("GRPC_TLS", "false")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	pb.RegisterDeviceServer(server, delayedDeviceServer{})
	serveResult := make(chan error, 1)
	go func() { serveResult <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		if serveErr := <-serveResult; serveErr != nil {
			t.Errorf("gRPC server: %v", serveErr)
		}
	})
	handler := &DevicesValues{grpcTarget: listener.Addr().String(), logger: zap.NewNop().Sugar()}
	if err = handler.sendViaGrpc(context.Background(), &models.Device{}, nil, "token"); err != nil {
		t.Fatalf("RPC completing after one second failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err = handler.sendViaGrpc(ctx, &models.Device{}, nil, "token"); status.Code(err) != codes.Canceled {
		t.Fatalf("cancelled request returned %v", err)
	}
}
