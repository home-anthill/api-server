package integration_tests

import (
	"api-server/api/grpc/device"
	"api-server/db"
	"api-server/initialization"
	"api-server/models"
	"api-server/testuutils"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

var currentDate = time.Now()

var deviceUUID = uuid.NewString()

// mocked GET controller API values
var controllerAcFeatureUUID = uuid.NewString()
var controllerValue = float32(22.34)

// mocked GET sensor API values
var temperatureFeatureUUID = uuid.NewString()
var lightFeatureUUID = uuid.NewString()
var humidityFeatureUUID = uuid.NewString()
var airpressureFeatureUUID = uuid.NewString()
var motionFeatureUUID = uuid.NewString()
var airqualityFeatureUUID = uuid.NewString()
var levelFeatureUUID = uuid.NewString()
var altitudeFeatureUUID = uuid.NewString()
var co2FeatureUUID = uuid.NewString()
var phFeatureUUID = uuid.NewString()
var iaqFeatureUUID = uuid.NewString()
var vocFeatureUUID = uuid.NewString()
var eco2FeatureUUID = uuid.NewString()
var temperatureSensorValue = float32(22.12)
var lightSensorValue = float32(17.1)
var humiditySensorValue = float32(55.12)
var airpressureSensorValue = float32(100.71)
var motionSensorValue = float32(1.0)
var airqualitySensorValue = float32(2.0)
var levelSensorValue = float32(1)
var altitudeSensorValue = float32(-12.5)
var co2SensorValue = float32(850)
var phSensorValue = float32(7.25)
var iaqSensorValue = float32(75.5)
var vocSensorValue = float32(0.75)
var eco2SensorValue = float32(650)

type deviceGrpcStub struct {
	device.UnimplementedDeviceServer
	ctx                context.Context
	logger             *zap.SugaredLogger
	setValuesRequests  chan *device.SetValuesRequest
	setValuesDelay     time.Duration
	setValuesStarted   chan struct{}
	setValuesCancelled chan error
}

func newDeviceGrpc(ctx context.Context, logger *zap.SugaredLogger) *deviceGrpcStub {
	return &deviceGrpcStub{
		ctx:               ctx,
		logger:            logger,
		setValuesRequests: make(chan *device.SetValuesRequest, 1),
	}
}

// Attention: this function stub name must match the one defined in .proto file
func (handler *deviceGrpcStub) GetValue(ctx context.Context, in *device.GetValueRequest) (*device.GetValueResponse, error) {
	fmt.Printf("gRPC stub - GetValue - received = %#v\n", in)
	return &device.GetValueResponse{
		// we create this partial mock response for all controller values for simplicity
		// so we don't distinguish between different feature names
		Value:      controllerValue,
		CreatedAt:  currentDate.UnixMilli(),
		ModifiedAt: currentDate.UnixMilli(),
	}, nil
}

// Attention: this function stub name must match the one defined in .proto file
func (handler *deviceGrpcStub) SetValues(ctx context.Context, in *device.SetValuesRequest) (*device.SetValueResponse, error) {
	handler.setValuesRequests <- in
	if handler.setValuesStarted != nil {
		close(handler.setValuesStarted)
	}
	if handler.setValuesDelay > 0 {
		timer := time.NewTimer(handler.setValuesDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			if handler.setValuesCancelled != nil {
				handler.setValuesCancelled <- ctx.Err()
			}
			return nil, status.FromContextError(ctx.Err()).Err()
		case <-timer.C:
		}
	}
	fmt.Printf("gRPC stub - SetValue - received = %#v\n", in)
	return &device.SetValueResponse{
		Status: "202",
		Command: &device.CommandStatus{CommandId: "4b159db4-b0d9-4ebe-8a8b-498c6af8a8fc", Status: "pending",
			ExpiresAt: time.Now().Add(15 * time.Second).UnixMilli()},
	}, nil
}

var _ = Describe("DevicesValues", func() {
	var ctx context.Context
	var logger *zap.SugaredLogger
	var router *gin.Engine
	var client *mongo.Client
	var collProfiles *mongo.Collection
	var collHomes *mongo.Collection
	var collDevices *mongo.Collection
	var grpcMockServer *grpc.Server
	var grpcStub *deviceGrpcStub
	var grpcListener net.Listener
	var httpMockServer *httptest.Server
	var oldGRPCURL string
	var oldGRPCURLSet bool

	var deviceController = models.Device{
		ID:           bson.NewObjectID(),
		Mac:          "11:22:33:44:55:66",
		Manufacturer: "test",
		Model:        "test",
		UUID:         deviceUUID,
		Features: []models.Feature{{
			UUID:   controllerAcFeatureUUID,
			Type:   "controller",
			Name:   "setpoint",
			Spec:   models.Spec{Format: models.Float, Min: new(0.0), Max: new(100.0), Step: new(0.01)},
			Enable: true,
			Order:  1,
			Unit:   "-",
		}},
		CreatedAt:  currentDate,
		ModifiedAt: currentDate,
	}
	// hybrid device like a thermostat
	// (temperature sensor + airconditioner)
	var deviceHybrid = models.Device{
		ID:           bson.NewObjectID(),
		Mac:          "CC:22:33:44:55:66",
		Manufacturer: "test",
		Model:        "test",
		UUID:         deviceUUID,
		Features: []models.Feature{{
			UUID:   controllerAcFeatureUUID,
			Type:   "controller",
			Name:   "ac-lg",
			Enable: true,
			Order:  1,
			Unit:   "-",
		}, {
			UUID:   temperatureFeatureUUID,
			Type:   "sensor",
			Name:   "temperature",
			Enable: true,
			Order:  2,
			Unit:   "°C",
		}},
		CreatedAt:  currentDate,
		ModifiedAt: currentDate,
	}
	var deviceSensor = models.Device{
		ID:           bson.NewObjectID(),
		Mac:          "AA:22:33:44:55:BB",
		Manufacturer: "test2",
		Model:        "test2",
		UUID:         deviceUUID,
		Features: []models.Feature{{
			UUID:   temperatureFeatureUUID,
			Type:   "sensor",
			Name:   "temperature",
			Enable: true,
			Order:  1,
			Unit:   "°C",
		}, {
			UUID:   lightFeatureUUID,
			Type:   "sensor",
			Name:   "light",
			Enable: true,
			Order:  2,
			Unit:   "lux",
		}, {
			UUID:   humidityFeatureUUID,
			Type:   "sensor",
			Name:   "humidity",
			Enable: true,
			Order:  3,
			Unit:   "%",
		}, {
			UUID:   airpressureFeatureUUID,
			Type:   "sensor",
			Name:   "airpressure",
			Enable: true,
			Order:  4,
			Unit:   "lux",
		}, {
			UUID:   motionFeatureUUID,
			Type:   "sensor",
			Name:   "motion",
			Enable: true,
			Order:  5,
			Unit:   "-",
		}, {
			UUID:   airqualityFeatureUUID,
			Type:   "sensor",
			Name:   "airquality",
			Enable: true,
			Order:  6,
			Unit:   "-",
		}, {
			UUID:   levelFeatureUUID,
			Type:   "sensor",
			Name:   "level",
			Enable: true,
			Order:  7,
			Unit:   "-",
		}, {
			UUID:   altitudeFeatureUUID,
			Type:   "sensor",
			Name:   "altitude",
			Enable: true,
			Order:  8,
			Unit:   "m",
		}, {
			UUID:   co2FeatureUUID,
			Type:   "sensor",
			Name:   "co2",
			Enable: true,
			Order:  9,
			Unit:   "ppm",
		}, {
			UUID:   phFeatureUUID,
			Type:   "sensor",
			Name:   "ph",
			Enable: true,
			Order:  10,
			Unit:   "pH",
		}, {
			UUID:   iaqFeatureUUID,
			Type:   "sensor",
			Name:   "iaq",
			Enable: true,
			Order:  11,
			Unit:   "IAQ",
		}, {
			UUID:   vocFeatureUUID,
			Type:   "sensor",
			Name:   "voc",
			Enable: true,
			Order:  12,
			Unit:   "ppm",
		}, {
			UUID:   eco2FeatureUUID,
			Type:   "sensor",
			Name:   "eco2",
			Enable: true,
			Order:  13,
			Unit:   "ppm",
		}},
		CreatedAt:  currentDate,
		ModifiedAt: currentDate,
	}

	keepAliveHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"alive": true}]`))
	})
	getSensorTemperatureHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(temperatureSensorValue, currentDate, currentDate)))
	})
	getSensorLightHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(lightSensorValue, currentDate, currentDate)))
	})
	getSensorHumidityHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(humiditySensorValue, currentDate, currentDate)))
	})
	getSensorAirpressureHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(airpressureSensorValue, currentDate, currentDate)))
	})
	getSensorMotionHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(motionSensorValue, currentDate, currentDate)))
	})
	getSensorAirqualityHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(airqualitySensorValue, currentDate, currentDate)))
	})
	getSensorLevelHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(levelSensorValue, currentDate, currentDate)))
	})
	getSensorAltitudeHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(altitudeSensorValue, currentDate, currentDate)))
	})
	getSensorCo2Handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(co2SensorValue, currentDate, currentDate)))
	})
	getSensorPhHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(phSensorValue, currentDate, currentDate)))
	})
	getSensorIaqHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(iaqSensorValue, currentDate, currentDate)))
	})
	getSensorVocHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(vocSensorValue, currentDate, currentDate)))
	})
	getSensorEco2Handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(getSensorJSONResponse(eco2SensorValue, currentDate, currentDate)))
	})

	BeforeEach(func() {
		ctx = context.Background()

		// Bind the mock gRPC listener before building the router. NewDevicesValues
		// reads GRPC_URL during initialization.MustStart(), so GRPC_URL must point
		// to this exact listener before MustStart runs. Use 127.0.0.1 and an
		// ephemeral port to avoid localhost IPv4/IPv6 ambiguity and fixed-port
		// collisions between specs.
		var errGrpc error
		grpcListener, errGrpc = net.Listen("tcp", "127.0.0.1:0")
		Expect(errGrpc).ShouldNot(HaveOccurred())

		// Save and restore GRPC_URL because this test overrides process-wide env.
		// The override must happen after the listener is bound, but before
		// initialization.MustStart() constructs the API handlers.
		oldGRPCURL, oldGRPCURLSet = os.LookupEnv("GRPC_URL")
		err := os.Setenv("GRPC_URL", grpcListener.Addr().String())
		Expect(err).ShouldNot(HaveOccurred())

		err = os.Setenv("LIMIT_TO_USER_EMAILS", "test@test.com")
		Expect(err).ShouldNot(HaveOccurred())

		// MustStart must stay after the GRPC_URL override. Moving this above the
		// override makes the handler keep the .env value, usually localhost:50051,
		// and the POST test can time out before reaching the stub.
		logger, router, client = initialization.MustStart()
		defer logger.Sync()

		collProfiles = db.GetCollections(client).Profiles
		collHomes = db.GetCollections(client).Homes
		collDevices = db.GetCollections(client).Devices

		// --------- start a gRPC server ---------
		grpcMockServer = grpc.NewServer()
		grpcStub = newDeviceGrpc(ctx, logger)
		device.RegisterDeviceServer(grpcMockServer, grpcStub)

		// --------- start an HTTP server ---------
		//registerResponse := `[{"id": 123412341234123412341234, "code": 200}]`
		mux := http.NewServeMux()
		mux.HandleFunc("/keepalive", keepAliveHandler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+temperatureFeatureUUID+"/temperature", getSensorTemperatureHandler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+lightFeatureUUID+"/light", getSensorLightHandler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+humidityFeatureUUID+"/humidity", getSensorHumidityHandler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+airpressureFeatureUUID+"/airpressure", getSensorAirpressureHandler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+motionFeatureUUID+"/motion", getSensorMotionHandler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+airqualityFeatureUUID+"/airquality", getSensorAirqualityHandler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+levelFeatureUUID+"/level", getSensorLevelHandler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+altitudeFeatureUUID+"/altitude", getSensorAltitudeHandler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+co2FeatureUUID+"/co2", getSensorCo2Handler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+phFeatureUUID+"/ph", getSensorPhHandler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+iaqFeatureUUID+"/iaq", getSensorIaqHandler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+vocFeatureUUID+"/voc", getSensorVocHandler)
		mux.HandleFunc("/sensors/"+deviceUUID+"/features/"+eco2FeatureUUID+"/eco2", getSensorEco2Handler)
		httpListener, errHTTP := net.Listen("tcp", "localhost:8000")
		logger.Infof("register_test - HTTP client listening at %s", httpListener.Addr().String())
		Expect(errHTTP).ShouldNot(HaveOccurred())
		httpMockServer = httptest.NewUnstartedServer(mux)
		// NewUnstartedServer creates a httpListener, so we need to Close that
		// httpListener and replace it with the one we created.
		httpMockServer.Listener.Close()
		httpMockServer.Listener = httpListener
		go func() {
			httpMockServer.Start()
		}()
	})

	// Start serving after nested BeforeEach hooks configure the stub.
	JustBeforeEach(func() {
		logger.Infof("register_test - gRPC client listening at %s", grpcListener.Addr().String())
		go func() {
			defer GinkgoRecover()
			errGrpc := grpcMockServer.Serve(grpcListener)
			// Stop() in AfterEach makes Serve return grpc.ErrServerStopped. That is
			// normal cleanup, not a test failure; report only unexpected serve errors.
			if errGrpc != nil && !errors.Is(errGrpc, grpc.ErrServerStopped) {
				Fail(fmt.Sprintf("gRPC mock server failed: %v", errGrpc))
			}
		}()
	})

	AfterEach(func() {
		grpcMockServer.Stop()
		httpMockServer.Close()
		testuutils.DropAllCollections(ctx, collProfiles, collHomes, collDevices)
		// Restore the process-wide GRPC_URL after this spec. Other integration
		// tests build their own routers from the environment and must not inherit
		// this spec's ephemeral mock address.
		if oldGRPCURLSet {
			err := os.Setenv("GRPC_URL", oldGRPCURL)
			Expect(err).ShouldNot(HaveOccurred())
		} else {
			err := os.Unsetenv("GRPC_URL")
			Expect(err).ShouldNot(HaveOccurred())
		}
	})

	Context("calling devicesvalues api GET", func() {
		BeforeEach(func() {
			err := testuutils.InsertOne(ctx, collDevices, deviceController)
			Expect(err).ShouldNot(HaveOccurred())
			err = testuutils.InsertOne(ctx, collDevices, deviceHybrid)
			Expect(err).ShouldNot(HaveOccurred())
			err = testuutils.InsertOne(ctx, collDevices, deviceSensor)
			Expect(err).ShouldNot(HaveOccurred())
		})

		When("profile owns a controller device", func() {

			It("should return both controller UUIDs when names match", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)

				err := testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceController.ID)
				Expect(err).ShouldNot(HaveOccurred())
				other := deviceController.Features[0]
				other.UUID = uuid.NewString()
				_, err = collDevices.UpdateOne(ctx, bson.M{"_id": deviceController.ID}, bson.M{"$push": bson.M{"features": other}})
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/api/devices/"+deviceController.ID.Hex()+"/values", nil)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))
				var deviceStates []models.DeviceFeatureState
				err = json.Unmarshal(recorder.Body.Bytes(), &deviceStates)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(deviceStates).To(HaveLen(2))
				Expect(deviceStates[0].FeatureUUID).To(Equal(deviceController.Features[0].UUID))
				Expect(deviceStates[1].FeatureUUID).To(Equal(other.UUID))
				Expect(deviceStates[0].Value).To(Equal(controllerValue))
				Expect(deviceStates[0].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[0].ModifiedAt).To(Equal(currentDate.UnixMilli()))
			})

			It("should return an error when the profile apiToken cannot be loaded", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)

				err := testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceController.ID)
				Expect(err).ShouldNot(HaveOccurred())
				_, err = collProfiles.UpdateOne(ctx, bson.M{"_id": profileRes.ID}, bson.M{
					"$unset": bson.M{"apiTokenEncrypted": ""},
				})
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/api/devices/"+deviceController.ID.Hex()+"/values", nil)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusInternalServerError))
				Expect(recorder.Body.String()).To(Equal(`{"error":"cannot get device values"}`))
			})
		})

		When("profile owns a sensor", func() {
			It("should get a list of values", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)

				err := testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceSensor.ID)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/api/devices/"+deviceSensor.ID.Hex()+"/values", nil)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))
				var deviceStates []models.DeviceFeatureState
				err = json.Unmarshal(recorder.Body.Bytes(), &deviceStates)
				Expect(err).ShouldNot(HaveOccurred())
				// order is the same of deviceSensor.Features
				Expect(deviceStates).To(HaveLen(13))
				Expect(deviceStates[0].FeatureUUID).To(Equal(temperatureFeatureUUID))
				Expect(deviceStates[0].Value).To(Equal(temperatureSensorValue))
				Expect(deviceStates[0].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[0].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[1].FeatureUUID).To(Equal(lightFeatureUUID))
				Expect(deviceStates[1].Value).To(Equal(lightSensorValue))
				Expect(deviceStates[1].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[1].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[2].FeatureUUID).To(Equal(humidityFeatureUUID))
				Expect(deviceStates[2].Value).To(Equal(humiditySensorValue))
				Expect(deviceStates[2].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[2].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[3].FeatureUUID).To(Equal(airpressureFeatureUUID))
				Expect(deviceStates[3].Value).To(Equal(airpressureSensorValue))
				Expect(deviceStates[3].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[3].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[4].FeatureUUID).To(Equal(motionFeatureUUID))
				Expect(deviceStates[4].Value).To(Equal(motionSensorValue))
				Expect(deviceStates[4].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[4].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[5].FeatureUUID).To(Equal(airqualityFeatureUUID))
				Expect(deviceStates[5].Value).To(Equal(airqualitySensorValue))
				Expect(deviceStates[5].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[5].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[6].FeatureUUID).To(Equal(levelFeatureUUID))
				Expect(deviceStates[6].Value).To(Equal(levelSensorValue))
				Expect(deviceStates[6].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[6].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[7].FeatureUUID).To(Equal(altitudeFeatureUUID))
				Expect(deviceStates[7].Value).To(Equal(altitudeSensorValue))
				Expect(deviceStates[7].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[7].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[8].FeatureUUID).To(Equal(co2FeatureUUID))
				Expect(deviceStates[8].Value).To(Equal(co2SensorValue))
				Expect(deviceStates[8].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[8].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[9].FeatureUUID).To(Equal(phFeatureUUID))
				Expect(deviceStates[9].Value).To(Equal(phSensorValue))
				Expect(deviceStates[9].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[9].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[10].FeatureUUID).To(Equal(iaqFeatureUUID))
				Expect(deviceStates[10].Value).To(Equal(iaqSensorValue))
				Expect(deviceStates[10].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[10].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[11].FeatureUUID).To(Equal(vocFeatureUUID))
				Expect(deviceStates[11].Value).To(Equal(vocSensorValue))
				Expect(deviceStates[11].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[11].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[12].FeatureUUID).To(Equal(eco2FeatureUUID))
				Expect(deviceStates[12].Value).To(Equal(eco2SensorValue))
				Expect(deviceStates[12].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[12].ModifiedAt).To(Equal(currentDate.UnixMilli()))
			})
		})

		When("profile owns a hybrid device (controller + sensor)", func() {
			It("should get a list of values", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)

				err := testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceHybrid.ID)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/api/devices/"+deviceHybrid.ID.Hex()+"/values", nil)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))
				var deviceStates []models.DeviceFeatureState
				err = json.Unmarshal(recorder.Body.Bytes(), &deviceStates)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(deviceStates).To(HaveLen(2))
				// to simplify testing setup we use a single mocked response for all controller values
				// for both setpoint and tolerance will return the same value in thi test
				Expect(deviceStates[0].FeatureUUID).To(Equal(controllerAcFeatureUUID))
				Expect(deviceStates[0].Value).To(Equal(controllerValue))
				Expect(deviceStates[0].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[0].ModifiedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[1].FeatureUUID).To(Equal(temperatureFeatureUUID))
				Expect(deviceStates[1].Value).To(Equal(temperatureSensorValue))
				Expect(deviceStates[1].CreatedAt).To(Equal(currentDate.UnixMilli()))
				Expect(deviceStates[1].ModifiedAt).To(Equal(currentDate.UnixMilli()))

			})
		})

		When("you pass bad inputs", func() {
			It("should return an error, because ...", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)

				badDeviceID := "bad_device_id"

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/api/devices/"+badDeviceID+"/values", nil)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"wrong format of the path param 'id'"}`))
			})
		})

		When("profile don't own any device", func() {
			It("should return an error, because you can get only devices owned by profile", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/api/devices/"+deviceController.ID.Hex()+"/values", nil)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"this device is not in your profile"}`))
			})
		})

		When("profile owns a device not in 'devices' collection", func() {
			It("should return an error, because device doesn't exist", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)

				unexistingDeviceID := bson.NewObjectID()

				err := testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, unexistingDeviceID)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/api/devices/"+unexistingDeviceID.Hex()+"/values", nil)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"cannot find device"}`))
			})
		})

		When("profile owns a sensor with an invalid UUID", func() {
			It("should return an error before calling the sensor service", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)

				deviceBadUUID := deviceSensor
				deviceBadUUID.ID = bson.NewObjectID()
				deviceBadUUID.UUID = "not-a-uuid"
				err := testuutils.InsertOne(ctx, collDevices, deviceBadUUID)
				Expect(err).ShouldNot(HaveOccurred())
				err = testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceBadUUID.ID)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/api/devices/"+deviceBadUUID.ID.Hex()+"/values", nil)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusInternalServerError))
				Expect(recorder.Body.String()).To(Equal(`{"error":"cannot get sensor value"}`))
			})
		})
	})

	Context("calling devicesvalues api POST", func() {
		BeforeEach(func() {
			err := testuutils.InsertOne(ctx, collDevices, deviceController)
			Expect(err).ShouldNot(HaveOccurred())
		})

		When("profile owns a controller device", func() {
			It("rejects values outside the stored feature spec", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)
				Expect(testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceController.ID)).To(Succeed())
				body := fmt.Sprintf(`[{"featureUuid":%q,"type":"controller","name":%q,"value":101}]`, deviceController.Features[0].UUID, deviceController.Features[0].Name)
				recorder := httptest.NewRecorder()
				request := httptest.NewRequest(http.MethodPost, "/api/devices/"+deviceController.ID.Hex()+"/values", bytes.NewBufferString(body))
				request.Header.Set("Cookie", cookieSession)
				request.Header.Set("Authorization", "Bearer "+jwtToken)
				router.ServeHTTP(recorder, request)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
			})

			When("values are checked against the stored feature specification", func() {
				DescribeTable("should validate the controller value",
					func(spec models.Spec, value float64, expectedStatus int) {
						jwtToken, cookieSession := testuutils.GetJwt(router)
						profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)
						err := testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceController.ID)
						Expect(err).ShouldNot(HaveOccurred())

						_, err = collDevices.UpdateOne(ctx, bson.M{"_id": deviceController.ID}, bson.M{"$set": bson.M{"features.0.spec": spec}})
						Expect(err).ShouldNot(HaveOccurred())

						body := fmt.Sprintf(`[{"featureUuid":%q,"type":"controller","name":%q,"value":%v}]`, deviceController.Features[0].UUID, deviceController.Features[0].Name, value)
						recorder := httptest.NewRecorder()
						req := httptest.NewRequest(http.MethodPost, "/api/devices/"+deviceController.ID.Hex()+"/values", bytes.NewBufferString(body))
						req.Header.Add("Cookie", cookieSession)
						req.Header.Add("Authorization", "Bearer "+jwtToken)
						req.Header.Add("Content-Type", `application/json`)
						router.ServeHTTP(recorder, req)

						Expect(recorder.Code).To(Equal(expectedStatus))
						if expectedStatus == http.StatusAccepted {
							var request *device.SetValuesRequest
							Expect(grpcStub.setValuesRequests).To(Receive(&request))
							Expect(request.GetFeatureValues()).To(HaveLen(1))
							Expect(request.GetFeatureValues()[0].GetValue()).To(Equal(float32(value)))
						} else {
							Expect(recorder.Body.String()).To(Equal(`{"error":"invalid device feature"}`))
							Expect(grpcStub.setValuesRequests).To(BeEmpty())
						}
					},
					Entry("accepts bool zero", models.Spec{Format: models.Bool}, 0.0, http.StatusAccepted),
					Entry("accepts bool one", models.Spec{Format: models.Bool}, 1.0, http.StatusAccepted),
					Entry("rejects other bool values", models.Spec{Format: models.Bool}, 2.0, http.StatusBadRequest),
					Entry("accepts a whole integer", models.Spec{Format: models.Int, Min: new(16.0), Max: new(30.0), Step: new(0.1)}, 20.0, http.StatusAccepted),
					Entry("rejects a fractional integer", models.Spec{Format: models.Int, Min: new(16.0), Max: new(30.0), Step: new(0.1)}, 20.5, http.StatusBadRequest),
					Entry("accepts a decimal step", models.Spec{Format: models.Float, Min: new(16.0), Max: new(30.0), Step: new(0.1)}, 22.1, http.StatusAccepted),
					Entry("accepts the minimum", models.Spec{Format: models.Float, Min: new(16.0), Max: new(30.0), Step: new(0.1)}, 16.0, http.StatusAccepted),
					Entry("accepts the maximum", models.Spec{Format: models.Float, Min: new(16.0), Max: new(30.0), Step: new(0.1)}, 30.0, http.StatusAccepted),
					Entry("rejects below the minimum", models.Spec{Format: models.Float, Min: new(16.0), Max: new(30.0), Step: new(0.1)}, 15.9, http.StatusBadRequest),
					Entry("rejects above the maximum", models.Spec{Format: models.Float, Min: new(16.0), Max: new(30.0), Step: new(0.1)}, 30.1, http.StatusBadRequest),
					Entry("rejects an off-step value", models.Spec{Format: models.Float, Min: new(16.0), Max: new(30.0), Step: new(0.1)}, 22.15, http.StatusBadRequest),
					Entry("accepts a list member", models.Spec{Format: models.List, List: []models.SpecListItem{{Value: -1}, {Value: 2}}}, -1.0, http.StatusAccepted),
					Entry("rejects an unlisted value", models.Spec{Format: models.List, List: []models.SpecListItem{{Value: -1}, {Value: 2}}}, 0.0, http.StatusBadRequest),
					Entry("rejects a missing specification", models.Spec{}, 0.0, http.StatusBadRequest),
					Entry("rejects an incomplete specification", models.Spec{Format: models.Float}, 0.0, http.StatusBadRequest),
				)
			})

			When("a command batch contains an invalid value", func() {
				It("should reject the entire batch without calling gRPC", func() {
					jwtToken, cookieSession := testuutils.GetJwt(router)
					profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)
					err := testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceController.ID)
					Expect(err).ShouldNot(HaveOccurred())

					_, err = collDevices.UpdateOne(ctx, bson.M{"_id": deviceController.ID}, bson.M{"$set": bson.M{"features.0.spec": models.Spec{Format: models.Bool}}})
					Expect(err).ShouldNot(HaveOccurred())

					feature := deviceController.Features[0]
					body := fmt.Sprintf(`[{"featureUuid":%q,"type":"controller","name":%q,"value":0},{"featureUuid":%q,"type":"controller","name":%q,"value":2}]`, feature.UUID, feature.Name, feature.UUID, feature.Name)
					recorder := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodPost, "/api/devices/"+deviceController.ID.Hex()+"/values", bytes.NewBufferString(body))
					req.Header.Add("Cookie", cookieSession)
					req.Header.Add("Authorization", "Bearer "+jwtToken)
					req.Header.Add("Content-Type", `application/json`)
					router.ServeHTTP(recorder, req)

					Expect(recorder.Code).To(Equal(http.StatusBadRequest))
					Expect(recorder.Body.String()).To(Equal(`{"error":"invalid device feature"}`))
					Expect(grpcStub.setValuesRequests).To(BeEmpty())
				})
			})

			When("gRPC takes more than one second", func() {
				BeforeEach(func() {
					grpcStub.setValuesDelay = 1100 * time.Millisecond
				})
				It("should set controller values when gRPC takes more than one second", func() {
					jwtToken, cookieSession := testuutils.GetJwt(router)
					profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)
					Expect(testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceController.ID)).To(Succeed())

					body := fmt.Sprintf(`[{"featureUuid":%q,"type":"controller","name":%q,"value":22.45}]`, deviceController.Features[0].UUID, deviceController.Features[0].Name)
					recorder := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodPost, "/api/devices/"+deviceController.ID.Hex()+"/values", bytes.NewBufferString(body))
					req.Header.Set("Cookie", cookieSession)
					req.Header.Set("Authorization", "Bearer "+jwtToken)
					req.Header.Set("Content-Type", "application/json")
					router.ServeHTTP(recorder, req)

					Expect(recorder.Code).To(Equal(http.StatusAccepted))
					Expect(recorder.Body.String()).To(ContainSubstring(`"status":"pending"`))
				})

			})

			When("the HTTP request is cancelled", func() {
				BeforeEach(func() {
					grpcStub.setValuesDelay = 10 * time.Second
					grpcStub.setValuesStarted = make(chan struct{})
					grpcStub.setValuesCancelled = make(chan error, 1)
				})
				It("should cancel the gRPC call when the HTTP request is cancelled", func() {
					jwtToken, cookieSession := testuutils.GetJwt(router)
					profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)
					Expect(testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceController.ID)).To(Succeed())

					body := fmt.Sprintf(`[{"featureUuid":%q,"type":"controller","name":%q,"value":22.45}]`, deviceController.Features[0].UUID, deviceController.Features[0].Name)
					requestCtx, cancel := context.WithCancel(context.Background())
					defer cancel()
					recorder := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodPost, "/api/devices/"+deviceController.ID.Hex()+"/values", bytes.NewBufferString(body)).WithContext(requestCtx)
					req.Header.Set("Cookie", cookieSession)
					req.Header.Set("Authorization", "Bearer "+jwtToken)
					req.Header.Set("Content-Type", "application/json")

					finished := make(chan struct{})
					go func() {
						defer close(finished)
						router.ServeHTTP(recorder, req)
					}()

					// Cancel only after the request reaches gRPC, past the DB lookups.
					Eventually(grpcStub.setValuesStarted, 3*time.Second).Should(BeClosed())
					cancel()
					Eventually(grpcStub.setValuesCancelled, time.Second).Should(Receive(Equal(context.Canceled)))
					Eventually(finished, time.Second).Should(BeClosed())

					// ServeHTTP has finished, so reading the recorder is race-safe.
					Expect(recorder.Code).To(Equal(http.StatusBadGateway))
					Expect(recorder.Body.String()).To(Equal(`{"error":"cannot submit controller command"}`))
				})
			})
			It("should forward only the updated controller when names match", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)

				err := testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceController.ID)
				Expect(err).ShouldNot(HaveOccurred())

				other := deviceController.Features[0]
				other.UUID = uuid.NewString()
				_, err = collDevices.UpdateOne(ctx, bson.M{"_id": deviceController.ID}, bson.M{"$push": bson.M{"features": other}})
				Expect(err).NotTo(HaveOccurred())

				devStates := []*models.DeviceFeatureState{{
					FeatureUUID: other.UUID,
					Type:        models.Controller,
					Name:        other.Name,
					Value:       float32(22.45),
				}}
				var deviceStates bytes.Buffer
				err = json.NewEncoder(&deviceStates).Encode(devStates)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/devices/"+deviceController.ID.Hex()+"/values", &deviceStates)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusAccepted))
				Expect(recorder.Body.String()).To(ContainSubstring(`"status":"pending"`))
				var forwarded *device.SetValuesRequest
				Expect(grpcStub.setValuesRequests).To(Receive(&forwarded))
				Expect(forwarded.GetFeatureValues()).To(HaveLen(1))
				Expect(forwarded.GetFeatureValues()[0].GetFeatureUuid()).To(Equal(other.UUID))
			})
		})

		When("you pass bad inputs", func() {
			DescribeTable("should reject an invalid controller value payload",
				func(value string) {
					jwtToken, cookieSession := testuutils.GetJwt(router)
					profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)
					err := testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceController.ID)
					Expect(err).ShouldNot(HaveOccurred())

					body := fmt.Sprintf(`[{"featureUuid":%q,"type":"controller","name":%q%s}]`, deviceController.Features[0].UUID, deviceController.Features[0].Name, value)
					recorder := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodPost, "/api/devices/"+deviceController.ID.Hex()+"/values", bytes.NewBufferString(body))
					req.Header.Add("Cookie", cookieSession)
					req.Header.Add("Authorization", "Bearer "+jwtToken)
					req.Header.Add("Content-Type", `application/json`)
					router.ServeHTTP(recorder, req)

					Expect(recorder.Code).To(Equal(http.StatusBadRequest))
					Expect(grpcStub.setValuesRequests).To(BeEmpty())
				},
				Entry("missing value", ""),
				Entry("null value", `,"value":null`),
				Entry("NaN is not valid JSON", `,"value":NaN`),
				Entry("infinity is not valid JSON", `,"value":Infinity`),
			)

			It("should return an error, because ...", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)

				badDeviceID := "bad_device_id"

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/devices/"+badDeviceID+"/values", nil)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"wrong format of the path param 'id'"}`))
			})

			It("should return an error, because body is missing", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/devices/"+deviceController.ID.Hex()+"/values", nil)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"invalid request payload"}`))
			})

			It("should return an error, because body is not valid", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)

				err := testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceController.ID)
				Expect(err).ShouldNot(HaveOccurred())

				devStates := []*models.DeviceFeatureState{{
					FeatureUUID: deviceController.Features[0].UUID,
					// type is a required field, but here it's missing
					// name is a required field, but here it's missing
					Value: float32(22.45),
				}}
				var deviceStates bytes.Buffer
				err = json.NewEncoder(&deviceStates).Encode(devStates)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/devices/"+deviceController.ID.Hex()+"/values", &deviceStates)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"invalid request body, these fields are not valid: type name"}`))
			})

			It("should return an error, because the feature is not a controller feature of that device", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)

				err := testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, deviceController.ID)
				Expect(err).ShouldNot(HaveOccurred())

				devStates := []*models.DeviceFeatureState{{
					FeatureUUID: uuid.NewString(),
					Type:        models.Controller,
					Name:        deviceController.Features[0].Name,
					Value:       float32(22.45),
				}}
				var deviceStates bytes.Buffer
				err = json.NewEncoder(&deviceStates).Encode(devStates)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/devices/"+deviceController.ID.Hex()+"/values", &deviceStates)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"invalid device feature"}`))
			})
		})

		When("profile don't own any device", func() {
			It("should return an error, because device is not owned by profile", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)

				devStates := []*models.DeviceFeatureState{{
					FeatureUUID: deviceController.Features[0].UUID,
					Type:        models.Controller,
					Name:        deviceController.Features[0].Name,
					Value:       float32(22.45),
				}}
				var deviceStates bytes.Buffer
				err := json.NewEncoder(&deviceStates).Encode(devStates)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/devices/"+deviceController.ID.Hex()+"/values", &deviceStates)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"this device is not in your profile"}`))
			})
		})

		When("profile owns a device not in 'devices' collection", func() {
			It("should return an error, because device doesn't exist", func() {
				jwtToken, cookieSession := testuutils.GetJwt(router)
				profileRes := testuutils.GetLoggedProfile(router, jwtToken, cookieSession)

				unexistingDeviceID := bson.NewObjectID()
				err := testuutils.AssignDeviceToProfile(ctx, collProfiles, profileRes.ID, unexistingDeviceID)
				Expect(err).ShouldNot(HaveOccurred())

				devStates := []*models.DeviceFeatureState{{
					FeatureUUID: deviceController.Features[0].UUID,
					Type:        models.Controller,
					Name:        deviceController.Features[0].Name,
					Value:       float32(22.45),
				}}
				var deviceStates bytes.Buffer
				err = json.NewEncoder(&deviceStates).Encode(devStates)
				Expect(err).ShouldNot(HaveOccurred())

				recorder := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/devices/"+unexistingDeviceID.Hex()+"/values", &deviceStates)
				req.Header.Add("Cookie", cookieSession)
				req.Header.Add("Authorization", "Bearer "+jwtToken)
				req.Header.Add("Content-Type", `application/json`)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusBadRequest))
				Expect(recorder.Body.String()).To(Equal(`{"error":"cannot find device"}`))
			})
		})
	})
})

func getSensorJSONResponse(value float32, currDate time.Time, modDate time.Time) string {
	return `{"value": ` + fmt.Sprintf("%f", value) + `, "createdAt": ` + fmt.Sprintf("%v", currDate.UnixMilli()) + `, "modifiedAt": ` + fmt.Sprintf("%v", modDate.UnixMilli()) + `}`
}
