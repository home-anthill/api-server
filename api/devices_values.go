package api

import (
	pb "api-server/api/grpc/device"
	"api-server/customerrors"
	"api-server/db"
	"api-server/models"
	"api-server/utils"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

const setValuesGRPCTimeout = 5 * time.Second

type deviceFeatureValueReq struct {
	FeatureUUID string      `json:"featureUuid" validate:"required"`
	Type        models.Type `json:"type" validate:"required"`
	Name        string      `json:"name" validate:"required"`
	Value       *float64    `json:"value" validate:"required"`
}

// DevicesValues handles reading and writing feature values for devices.
type DevicesValues struct {
	client            *mongo.Client
	collDevices       *mongo.Collection
	collProfiles      *mongo.Collection
	collHomes         *mongo.Collection
	logger            *zap.SugaredLogger
	grpcTarget        string
	sensorGetValueURL string
	validate          *validator.Validate
}

func decryptProfileAPIToken(profile *models.Profile) (string, error) {
	if profile.APITokenEncrypted != "" {
		return utils.DecryptAPIToken(profile.APITokenEncrypted)
	}
	return "", fmt.Errorf("profile has no usable api token")
}

// NewDevicesValues constructs a DevicesValues handler with the given dependencies.
func NewDevicesValues(logger *zap.SugaredLogger, client *mongo.Client, validate *validator.Validate) *DevicesValues {
	grpcURL := os.Getenv("GRPC_URL")
	sensorServerURL := os.Getenv("HTTP_SENSOR_SERVER") + ":" + os.Getenv("HTTP_SENSOR_PORT")
	sensorGetValueURL := sensorServerURL + os.Getenv("HTTP_SENSOR_GETVALUE_API")

	return &DevicesValues{
		client:            client,
		collDevices:       db.GetCollections(client).Devices,
		collProfiles:      db.GetCollections(client).Profiles,
		collHomes:         db.GetCollections(client).Homes,
		logger:            logger,
		grpcTarget:        grpcURL,
		sensorGetValueURL: sensorGetValueURL,
		validate:          validate,
	}
}

// ------------------------------ Public methods ------------------------------

// GetValuesDevice function
func (dv *DevicesValues) GetValuesDevice(c *gin.Context) {
	dv.logger.Info("REST - GET - GetValuesDevice called")

	objectID, errID := bson.ObjectIDFromHex(c.Param("id"))
	if errID != nil {
		dv.logger.Error("REST - GET - GetValuesDevice - wrong format of the path param 'id'")
		c.JSON(http.StatusBadRequest, gin.H{"error": "wrong format of the path param 'id'"})
		return
	}

	// retrieve current profile object from database using the authenticated context
	profile, err := utils.GetLoggedProfileFromContext(c, dv.collProfiles)
	if err != nil {
		dv.logger.Error("REST - GET - GetValuesDevice - cannot find profile")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "cannot find profile"})
		return
	}

	// check if device is in profile (device owned by profile)

	if !utils.Contains(profile.Devices, objectID) {
		dv.logger.Error("REST - GET - GetValuesDevice - this device is not in your profile")
		c.JSON(http.StatusBadRequest, gin.H{"error": "this device is not in your profile"})
		return
	}
	// get device from db
	device, err := dv.getDevice(c.Request.Context(), objectID)
	if err != nil {
		dv.logger.Error("REST - GET - GetValuesDevice - cannot find device")
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot find device"})
		return
	}

	var deviceFeatureStates []models.DeviceFeatureState
	for _, feature := range device.Features {
		dv.logger.Debugf("REST - GET - GetValuesDevice - feature = %v", feature)
		if feature.Type == models.Controller {
			apiToken, err := decryptProfileAPIToken(&profile)
			if err != nil {
				dv.logger.Error("REST - GET - GetValuesDevice - cannot load profile api token")
				c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot get device values"})
				return
			}
			state, err := dv.getControllerValue(c.Request.Context(), &device, &feature, apiToken)
			if err != nil {
				dv.logger.Errorf("REST - GET - GetValuesDevice - cannot get values via gRPC, err = %v", err)
				c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot get values"})
				return
			}
			deviceFeatureStates = append(deviceFeatureStates, *state)
		} else {
			if !utils.IsValidUUID(device.UUID) || !utils.IsValidUUID(feature.UUID) {
				dv.logger.Errorf("REST - GetValuesDevice - invalid UUID format: device=%s feature=%s", device.UUID, feature.UUID)
				c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot get sensor value"})
				return
			}
			path := dv.sensorGetValueURL + url.PathEscape(device.UUID) + "/features/" + url.PathEscape(feature.UUID) + "/" + url.PathEscape(feature.Name)
			dv.logger.Debugf("REST - GetValuesDevice - path = %s\n", path)
			_, result, err := utils.Get(path)
			if err != nil {
				dv.logger.Errorf("REST - GetValuesDevice - cannot get sensor value from remote service = %#v", err)
				c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot get sensor value"})
				return
			}

			sensorFeatureValue := models.DeviceFeatureState{}
			err = json.Unmarshal([]byte(result), &sensorFeatureValue)
			if err != nil {
				dv.logger.Errorf("REST - GetValuesDevice - cannot unmarshal JSON response from sensor value remote service = %#v", err)
				c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot get sensor value"})
				return
			}
			// add to the object with the value also other information
			// to associate the value to the specific feature
			sensorFeatureValue.FeatureUUID = feature.UUID
			sensorFeatureValue.Type = feature.Type
			sensorFeatureValue.Name = feature.Name

			dv.logger.Debugf("REST - GetValuesDevice - sensor value for feature = %s is = %#v\n", feature.Name, sensorFeatureValue)
			deviceFeatureStates = append(deviceFeatureStates, sensorFeatureValue)
		}
	}
	c.JSON(http.StatusOK, deviceFeatureStates)
}

// PostValuesDevice function
func (dv *DevicesValues) PostValuesDevice(c *gin.Context) {
	dv.logger.Info("REST - POST - PostValuesDevice called")

	objectID, errID := bson.ObjectIDFromHex(c.Param("id"))
	if errID != nil {
		dv.logger.Errorf("REST - GET - PostValuesDevice - wrong format of the path param 'id', err %#v", errID)
		c.JSON(http.StatusBadRequest, gin.H{"error": "wrong format of the path param 'id'"})
		return
	}

	var featureStates []deviceFeatureValueReq
	if err := c.ShouldBindJSON(&featureStates); err != nil {
		dv.logger.Errorf("REST - POST - PostValuesDevice - invalid request payload, err %#v", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request payload"})
		return
	}

	for _, fs := range featureStates {
		err := dv.validate.Struct(fs)
		if err != nil {
			dv.logger.Errorf("REST - POST - PostValuesDevice - request body is not valid, err %#v", err)
			var errFields = utils.GetErrorMessage(err)
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body, these fields are not valid:" + errFields})
			return
		}
	}

	// retrieve current profile object from database using the authenticated context
	profile, err := utils.GetLoggedProfileFromContext(c, dv.collProfiles)
	if err != nil {
		dv.logger.Errorf("REST - GET - PostValuesDevice - cannot find profile, err %#v", err)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "cannot find profile"})
		return
	}

	// check if device is in profile (device owned by profile)
	if !utils.Contains(profile.Devices, objectID) {
		dv.logger.Error("REST - POST - PostValuesDevice - this is not your device")
		c.JSON(http.StatusBadRequest, gin.H{"error": "this device is not in your profile"})
		return
	}
	// get device from db
	device, err := dv.getDevice(c.Request.Context(), objectID)
	if err != nil {
		dv.logger.Errorf("REST - POST - PostValuesDevice - cannot find device, err %#v", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot find device"})
		return
	}
	if err = dv.validateFeatureStatesForDevice(&device, featureStates); err != nil {
		dv.logger.Errorf("REST - POST - PostValuesDevice - unauthorized feature state, err %#v", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid device feature"})
		return
	}

	apiToken, err := decryptProfileAPIToken(&profile)
	if err != nil {
		dv.logger.Error("REST - POST - SetValuesDevice - cannot load profile api token")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot set device values"})
		return
	}

	states := utils.MapSlice(featureStates, func(state deviceFeatureValueReq) models.DeviceFeatureState {
		return models.DeviceFeatureState{FeatureUUID: state.FeatureUUID, Type: state.Type, Name: state.Name, Value: float32(*state.Value)}
	})
	response, err := dv.sendViaGrpc(c.Request.Context(), &device, states, apiToken)
	if err != nil {
		dv.logger.Errorw("Cannot submit controller command", "error", err)
		switch status.Code(err) {
		case codes.InvalidArgument:
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid controller command"})
		case codes.Aborted:
			c.JSON(http.StatusConflict, gin.H{"error": "another command is pending"})
		default:
			c.JSON(http.StatusBadGateway, gin.H{"error": "cannot submit controller command"})
		}
		return
	}
	if response.GetCommand() == nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "missing command status"})
		return
	}
	result := commandJSON(response.GetCommand())
	result["statusUrl"] = "/api/devices/" + objectID.Hex() + "/commands/" + response.Command.CommandId
	if response.Status == "409" {
		result["message"] = "Another command is pending"
		c.JSON(http.StatusConflict, result)
		return
	}
	c.Header("Location", result["statusUrl"].(string))
	c.JSON(http.StatusAccepted, result)
}

func (dv *DevicesValues) GetCommand(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, err := bson.ObjectIDFromHex(c.Param("id"))
	commandID := c.Param("commandId")
	if err != nil || !utils.IsValidUUID(commandID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid device or command ID"})
		return
	}
	profile, err := utils.GetLoggedProfileFromContext(c, dv.collProfiles)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "cannot find profile"})
		return
	}
	if !utils.Contains(profile.Devices, id) {
		c.JSON(http.StatusNotFound, gin.H{"error": "command not found"})
		return
	}
	dev, err := dv.getDevice(c.Request.Context(), id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "device not found"})
		return
	}
	dialOption, _, err := utils.BuildSecurityDialOption()
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "cannot read command status"})
		return
	}
	conn, err := grpc.NewClient(dv.grpcTarget, dialOption)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "cannot read command status"})
		return
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(c.Request.Context(), setValuesGRPCTimeout)
	defer cancel()
	command, err := pb.NewDeviceClient(conn).GetCommand(ctx, &pb.GetCommandRequest{
		DeviceUuid: dev.UUID,
		CommandId: commandID,
	})
	if status.Code(err) == codes.NotFound {
		c.JSON(http.StatusNotFound, gin.H{"error": "command not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "cannot read command status"})
		return
	}
	c.JSON(http.StatusOK, commandJSON(command))
}

// ------------------------------ Private methods ------------------------------

// getControllerValue calls gRPC to get a single controller feature value.
// Having this as a separate function ensures that defer runs at the end of
// each call, avoiding the resource leak that occurs with defer inside a for-loop.
func (dv *DevicesValues) getControllerValue(parentCtx context.Context, device *models.Device, feature *models.Feature, apiToken string) (*models.DeviceFeatureState, error) {
	conn, err := grpc.NewClient(dv.grpcTarget, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	client := pb.NewDeviceClient(conn)
	ctx, cancel := context.WithTimeout(parentCtx, setValuesGRPCTimeout)
	defer cancel()

	response, err := client.GetValue(ctx, &pb.GetValueRequest{
		Id:          device.ID.Hex(),
		DeviceUuid:  device.UUID,
		FeatureUuid: feature.UUID,
		FeatureName: feature.Name,
		Mac:         device.Mac,
		ApiToken:    apiToken,
	})
	if err != nil {
		return nil, err
	}

	return &models.DeviceFeatureState{
		FeatureUUID: feature.UUID,
		Name:        feature.Name,
		Type:        feature.Type,
		Value:       response.Value,
		CreatedAt:   response.CreatedAt,
		ModifiedAt:  response.ModifiedAt,
	}, nil
}

func (dv *DevicesValues) sendViaGrpc(parentCtx context.Context, device *models.Device, featureStates []models.DeviceFeatureState, apiToken string) (*pb.SetValueResponse, error) {
	dv.logger.Infof("gRPC - sendViaGrpc - Called with featureStates = %#v", featureStates)

	// Set up a connection to the gRPC server.
	securityDialOption, isSecure, err := utils.BuildSecurityDialOption()
	if err != nil {
		dv.logger.Errorf("gRPC - sendViaGrpc - Cannot build security dial option object!, err %#v", err)
		return nil, customerrors.Wrap(http.StatusInternalServerError, err, "Cannot create securityDialOption to prepare the gRPC connection")
	}
	if isSecure {
		dv.logger.Info("gRPC - sendViaGrpc - GRPC secure enabled!")
	} else {
		dv.logger.Info("gRPC - sendViaGrpc - GRPC secure NOT enabled!")
	}

	conn, err := grpc.NewClient(dv.grpcTarget, securityDialOption)
	if err != nil {
		dv.logger.Errorf("gRPC - sendViaGrpc - cannot connect via gRPC, err %#v", err)
		return nil, customerrors.GrpcSendError{
			Status:  customerrors.ConnectionError,
			Message: "Cannot connect to api-devices",
		}
	}
	defer conn.Close()
	client := pb.NewDeviceClient(conn)

	// -------------------------------------------------------
	// I reach this point only if I can connect to gRPC SERVER
	// -------------------------------------------------------
	dv.logger.Info("gRPC - sendViaGrpc - gRPC server connected")

	ctx, cancel := context.WithTimeout(parentCtx, setValuesGRPCTimeout)
	defer cancel()

	requests := utils.MapSlice(featureStates, func(featureState models.DeviceFeatureState) *pb.SetValueRequest {
		return &pb.SetValueRequest{
			FeatureUuid: featureState.FeatureUUID,
			FeatureName: featureState.Name,
			Value:       featureState.Value,
		}
	})
	dv.logger.Debugf("gRPC - sendViaGrpc - requests request = %#v", requests)

	response, errSend := client.SetValues(ctx, &pb.SetValuesRequest{
		Id:            device.ID.Hex(),
		DeviceUuid:    device.UUID,
		Mac:           device.Mac,
		ApiToken:      apiToken,
		FeatureValues: requests,
	})
	if errSend != nil {
		if grpcStatus, ok := status.FromError(errSend); ok {
			dv.logger.Errorw("gRPC - sendViaGrpc - SetValues failed",
				"code", grpcStatus.Code().String(),
				"message", grpcStatus.Message(),
				"target", dv.grpcTarget,
				"timeout", setValuesGRPCTimeout.String(),
			)
		} else {
			dv.logger.Errorf("gRPC - sendViaGrpc - SetValues failed, err %v", errSend)
		}
		return nil, errSend
	}

	return response, nil
}

func (dv *DevicesValues) validateFeatureStatesForDevice(device *models.Device, featureStates []deviceFeatureValueReq) error {
	if len(featureStates) == 0 {
		return fmt.Errorf("feature state list is empty")
	}

	controllerFeatures := make(map[string]models.Feature, len(device.Features))
	for _, feature := range device.Features {
		if feature.Type != models.Controller {
			continue
		}
		controllerFeatures[feature.UUID] = feature
	}

	for _, featureState := range featureStates {
		feature, found := controllerFeatures[featureState.FeatureUUID]
		if !found {
			return fmt.Errorf("feature %s is not a controller feature on device %s", featureState.FeatureUUID, device.ID.Hex())
		}
		if !feature.Enable {
			return fmt.Errorf("feature %s is disabled on device %s", featureState.FeatureUUID, device.ID.Hex())
		}
		if featureState.Type != models.Controller || featureState.Name != feature.Name {
			return fmt.Errorf("feature %s does not match device feature metadata", featureState.FeatureUUID)
		}
		if featureState.Value == nil || !validControllerValue(feature.Spec, *featureState.Value) {
			return fmt.Errorf("feature %s value does not match its specification", featureState.FeatureUUID)
		}
	}
	return nil
}

func (dv *DevicesValues) getDevice(ctx context.Context, deviceID bson.ObjectID) (models.Device, error) {
	dv.logger.Debug("getDevice - searching device with objectId: ", deviceID)
	var device models.Device
	err := dv.collDevices.FindOne(ctx, bson.M{
		"_id": deviceID,
	}).Decode(&device)
	dv.logger.Debug("Device found: ", device)
	return device, err
}

func validControllerValue(spec models.Spec, value float64) bool {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Abs(value) > math.MaxFloat32 {
		return false
	}
	switch spec.Format {
	case models.Bool:
		return value == 0 || value == 1
	case models.List:
		for _, item := range spec.List {
			if value == float64(item.Value) {
				return true
			}
		}
	case models.Int, models.Float:
		if spec.Min == nil || spec.Max == nil || spec.Step == nil || *spec.Step <= 0 ||
			value < *spec.Min || value > *spec.Max || (spec.Format == models.Int && value != math.Trunc(value)) {
			return false
		}
		steps := (value - *spec.Min) / *spec.Step
		// Allow rounding error in decimal steps such as 0.1.
		return math.Abs(steps-math.Round(steps)) <= 1e-9
	}
	return false
}

func commandJSON(command *pb.CommandStatus) gin.H {
	values := make([]gin.H, 0, len(command.AppliedValues))
	for _, value := range command.AppliedValues {
		values = append(values, gin.H{"featureUuid": value.FeatureUuid, "value": value.Value})
	}
	return gin.H{
		"commandId":     command.CommandId,
		"status":        command.Status,
		"expiresAt":     command.ExpiresAt,
		"message":       command.Message,
		"appliedValues": values,
	}
}
