package api

import (
	devicepb "api-server/api/grpc/device"
	"api-server/customerrors"
	"api-server/db"
	"api-server/models"
	"api-server/utils"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

// AssignDeviceReq is the request body for assigning a device to a home room.
type AssignDeviceReq struct {
	HomeID string `json:"homeId" validate:"required"`
	RoomID string `json:"roomId" validate:"required"`
	Name   string `json:"name" validate:"omitempty,max=32"`
}

// UpdateFeatureNotificationReq is the request body for muting or unmuting notifications for a device feature.
type UpdateFeatureNotificationReq struct {
	NotificationSilenced *bool `json:"notificationSilenced"`
}

type FeatureNotificationPreference struct {
	FeatureUUID          string `json:"featureUuid"`
	NotificationSilenced bool   `json:"notificationSilenced"`
}

// GetNotificationPreferences returns Redis preferences for every registered feature.
func (d *Devices) GetNotificationPreferences(c *gin.Context) {
	id, err := bson.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid device id"})
		return
	}
	profile, err := utils.GetLoggedProfileFromContext(c, d.collProfiles)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "cannot find profile"})
		return
	}
	if !utils.Contains(profile.Devices, id) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "device does not belong to profile"})
		return
	}
	var device models.Device
	if err = d.collDevices.FindOne(c.Request.Context(), bson.M{"_id": id}).Decode(&device); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot find device"})
		return
	}
	if !utils.IsValidUUID(device.UUID) {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "invalid device UUID"})
		return
	}
	_, body, err := utils.Get(d.alarmsByUUIDURL + url.PathEscape(device.UUID) + "/notification-preferences")
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "cannot get notification preferences"})
		return
	}
	var preferences []FeatureNotificationPreference
	if err = json.Unmarshal([]byte(body), &preferences); err != nil || preferences == nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "invalid notification preferences"})
		return
	}
	byFeature := make(map[string]bool, len(preferences))
	for _, preference := range preferences {
		byFeature[preference.FeatureUUID] = preference.NotificationSilenced
	}
	result := make([]FeatureNotificationPreference, 0, len(device.Features))
	for _, feature := range device.Features {
		result = append(result, FeatureNotificationPreference{FeatureUUID: feature.UUID, NotificationSilenced: byFeature[feature.UUID]})
	}
	c.JSON(http.StatusOK, result)
}

// Devices handles device registration, lookup, and deletion.
type Devices struct {
	client          *mongo.Client
	collDevices     *mongo.Collection
	collProfiles    *mongo.Collection
	collHomes       *mongo.Collection
	logger          *zap.SugaredLogger
	validate        *validator.Validate
	grpcTarget      string
	onlineByUUIDURL string
	alarmsByUUIDURL string
	sensorByUUIDURL string
}

// NewDevices constructs a Devices handler with the given dependencies.
func NewDevices(logger *zap.SugaredLogger, client *mongo.Client, validate *validator.Validate) *Devices {
	grpcURL := os.Getenv("GRPC_URL")
	onlineServerURL := os.Getenv("HTTP_ALARM_SERVER") + ":" + os.Getenv("HTTP_ALARM_PORT")
	onlineByUUIDURL := onlineServerURL + os.Getenv("HTTP_ALARM_ONLINE_API")
	alarmsByUUIDURL := onlineServerURL + os.Getenv("HTTP_ALARM_ALARMS_API")
	sensorServerURL := os.Getenv("HTTP_SENSOR_SERVER") + ":" + os.Getenv("HTTP_SENSOR_PORT")
	sensorByUUIDURL := sensorServerURL + os.Getenv("HTTP_SENSOR_GETVALUE_API")

	return &Devices{
		client:          client,
		collDevices:     db.GetCollections(client).Devices,
		collProfiles:    db.GetCollections(client).Profiles,
		collHomes:       db.GetCollections(client).Homes,
		logger:          logger,
		validate:        validate,
		grpcTarget:      grpcURL,
		onlineByUUIDURL: onlineByUUIDURL,
		alarmsByUUIDURL: alarmsByUUIDURL,
		sensorByUUIDURL: sensorByUUIDURL,
	}
}

// GetDevices function
func (d *Devices) GetDevices(c *gin.Context) {
	d.logger.Info("REST - GET - GetDevices called")

	// retrieve current profile identity from the authenticated context
	profileSession, err := utils.GetProfileFromContext(c)
	if err != nil {
		d.logger.Error("REST - GET - GetDevices - cannot find profile")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "cannot find profile"})
		return
	}

	// search profile in DB
	// This is required to get fresh data from db, because data in session could be outdated
	var profile models.Profile
	err = d.collProfiles.FindOne(c.Request.Context(), bson.M{
		"_id": profileSession.ID,
	}).Decode(&profile)
	if err != nil {
		d.logger.Error("REST - GET - GetDevices - cannot find profile")
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot find profile"})
		return
	}
	// extract Devices from db
	cur, errDevices := d.collDevices.Find(c.Request.Context(), bson.M{
		"_id": bson.M{"$in": profile.Devices},
	})
	if errDevices != nil {
		d.logger.Error("REST - GET - GetDevices - cannot find device in profile")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot find device in profile"})
		return
	}
	defer cur.Close(c.Request.Context())

	devices := make([]models.Device, 0)
	for cur.Next(c.Request.Context()) {
		var device models.Device
		if err := cur.Decode(&device); err != nil {
			d.logger.Errorf("REST - GET - GetDevices - cannot decode device, err = %v", err)
			continue
		}
		devices = append(devices, device)
	}
	c.JSON(http.StatusOK, devices)
}

// DeleteDevice function
func (d *Devices) DeleteDevice(c *gin.Context) {
	d.logger.Info("REST - DELETE - DeleteDevice called")

	objectID, err := bson.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		d.logger.Error("REST - GET - DeleteDevice - wrong format of device id")
		c.JSON(http.StatusBadRequest, gin.H{"error": "wrong format of device id"})
		return
	}

	// retrieve current profile identity from the authenticated context
	profileSession, err := utils.GetProfileFromContext(c)
	if err != nil {
		d.logger.Error("REST - GET - DeleteDevice - cannot find profile")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "cannot find profile"})
		return
	}

	// search profile in DB
	// This is required to get fresh data from db, because data in session could be outdated
	var profile models.Profile
	err = d.collProfiles.FindOne(c.Request.Context(), bson.M{
		"_id": profileSession.ID,
	}).Decode(&profile)
	if err != nil {
		d.logger.Error("REST - DELETE - DeleteDevices - cannot find profile")
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot find profile"})
		return
	}
	// check if the profile contains that device -> if profile is the owner of that device
	found := utils.Contains(profile.Devices, objectID)
	if !found {
		d.logger.Error("REST - DELETE - DeleteDevices - cannot delete device, because it is not in your profile")
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot delete device, because it is not in your profile"})
		return
	}

	// search device in DB
	var device models.Device
	err = d.collDevices.FindOne(c.Request.Context(), bson.M{
		"_id": objectID,
	}).Decode(&device)
	if err != nil {
		d.logger.Error("REST - DELETE - DeleteDevices - cannot find device")
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot find device"})
		return
	}

	err = d.deleteRemoteDeviceState(c.Request.Context(), device)
	if err != nil {
		d.logger.Errorf("REST - DELETE - DeleteDevices - cannot cleanup remote device state, err = %#v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot cleanup device state"})
		return
	}

	// start-session
	dbSession, err := d.client.StartSession()
	if err != nil {
		d.logger.Errorf("REST - DELETE - DeleteDevices - cannot start a db session %#v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "unknown error while trying to remove a device"})
		return
	}
	// Defers ending the session after the transaction is committed or ended
	defer dbSession.EndSession(c.Request.Context())

	_, errTrans := dbSession.WithTransaction(c.Request.Context(), func(sessionCtx context.Context) (interface{}, error) {
		// Official `mongo-driver` documentation state: "callback may be run
		// multiple times during WithTransaction due to retry attempts, so it must be idempotent."

		// update all rooms of homes owned by the profile removing the deviceId
		filter := bson.M{
			// filter homes owned by the profile
			"_id": bson.M{"$in": profile.Homes},
		}
		update := bson.M{
			"$pull": bson.M{
				// using the `all positional operator` https://www.mongodb.com/docs/manual/reference/operator/update/positional-all/
				"rooms.$[].devices": objectID,
			},
		}
		if _, err := d.collHomes.UpdateMany(sessionCtx, filter, update); err != nil {
			d.logger.Errorf("REST - DELETE - DeleteDevices - cannot update all rooms, err = %#v", err)
			return nil, err
		}

		// update profile removing the device from devices
		if _, err := d.collProfiles.UpdateOne(
			sessionCtx,
			bson.M{"_id": profileSession.ID},
			bson.M{"$pull": bson.M{"devices": objectID}},
		); err != nil {
			d.logger.Errorf("REST - DELETE - DeleteDevices - cannot remove device from profile, err = %#v", err)
			return nil, err
		}

		// remove device
		if _, err := d.collDevices.DeleteOne(sessionCtx, bson.M{
			"_id": objectID,
		}); err != nil {
			d.logger.Errorf("REST - DELETE - DeleteDevices - cannot remove device")
			return nil, err
		}

		return nil, nil
	}, options.Transaction().SetWriteConcern(writeconcern.Majority()))
	if errTrans != nil {
		d.logger.Errorf("REST - DELETE - DeleteDevices - cannot remove device updating rooms and profile in transaction, errTrans = %#v", errTrans)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot remove device updating rooms and profile"})
		return
	}

	d.logger.Infow("AUDIT - device deleted",
		"profileID", profileSession.ID.Hex(),
		"deviceID", objectID.Hex(),
		"deviceUUID", device.UUID,
	)
	c.JSON(http.StatusOK, gin.H{"message": "device has been deleted"})
}

func (d *Devices) deleteRemoteDeviceState(ctx context.Context, device models.Device) error {
	for _, feature := range device.Features {
		switch feature.Type {
		case models.Sensor:
			if err := d.deleteSensorFeature(device, feature); err != nil {
				return err
			}
		case models.Controller:
			if err := d.deleteControllerFeature(ctx, device, feature); err != nil {
				return err
			}
		}
		if err := d.deleteAlarmFeature(device, feature); err != nil {
			return err
		}
	}

	if onlineFeature := utils.GetOnlineFeature(device.Features); onlineFeature != nil {
		if err := d.deleteOnlineFeature(device, *onlineFeature); err != nil {
			return err
		}
	}
	return nil
}

// PutAssignDeviceToHomeRoom assigns a device to a room within a home and optionally sets the device name.
func (d *Devices) PutAssignDeviceToHomeRoom(c *gin.Context) {
	d.logger.Info("REST - PUT - PutAssignDeviceToHomeRoom called")

	deviceID, err := bson.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		d.logger.Error("REST - PUT - PutAssignDeviceToHomeRoom - wrong format of device 'id' path param")
		c.JSON(http.StatusBadRequest, gin.H{"error": "wrong format of device 'id' path param"})
		return
	}

	var assignDeviceReq AssignDeviceReq
	if err = c.ShouldBindJSON(&assignDeviceReq); err != nil {
		d.logger.Error("REST - PUT - PutAssignDeviceToHomeRoom - Cannot bind request body", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request payload"})
		return
	}
	if err = d.validate.Struct(assignDeviceReq); err != nil {
		d.logger.Errorf("REST - PUT - PutAssignDeviceToHomeRoom - request body is not valid, err %#v", err)
		var errFields = utils.GetErrorMessage(err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body, these fields are not valid:" + errFields})
		return
	}
	homeObjID, errHome := bson.ObjectIDFromHex(assignDeviceReq.HomeID)
	roomObjID, errRoom := bson.ObjectIDFromHex(assignDeviceReq.RoomID)
	if errHome != nil || errRoom != nil {
		d.logger.Error("REST - PUT - PutAssignDeviceToHomeRoom - wrong format of one of the values in body")
		c.JSON(http.StatusBadRequest, gin.H{"error": "wrong format of one of the values in body"})
		return
	}

	// retrieve current profile identity from the authenticated context
	profileSession, err := utils.GetProfileFromContext(c)
	if err != nil {
		d.logger.Error("REST - GET - PutAssignDeviceToHomeRoom - cannot find profile")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "cannot find profile"})
		return
	}
	// get the profile from db
	var profile models.Profile
	err = d.collProfiles.FindOne(c.Request.Context(), bson.M{
		"_id": profileSession.ID,
	}).Decode(&profile)
	if err != nil {
		d.logger.Error("REST - GET - PutAssignDeviceToHomeRoom - cannot find profile in db")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "cannot find profile"})
		return
	}

	// 1. profile must be the owner of device with id = `deviceID`
	if _, found := utils.Find(profile.Devices, deviceID); !found {
		d.logger.Errorf("REST - GET - PutAssignDeviceToHomeRoom - profile must be the owner of device with id = '%s'", deviceID)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "you are not the owner of this device id = " + deviceID.Hex()})
		return
	}

	// 2. profile must be the owner of home with id = `assignDeviceReq.HomeID`
	if _, found := utils.Find(profile.Homes, homeObjID); !found {
		d.logger.Errorf("REST - GET - PutAssignDeviceToHomeRoom - profile must be the owner of home with id = '%s'", assignDeviceReq.HomeID)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "you are not the owner of home id = " + assignDeviceReq.HomeID})
		return
	}

	// 3. `assignDeviceReq.RoomID` must be a room of home with id = `assignDeviceReq.HomeID`
	var home models.Home
	err = d.collHomes.FindOne(c.Request.Context(), bson.M{
		"_id": homeObjID,
	}).Decode(&home)
	if err != nil {
		d.logger.Errorf("REST - PUT - PutAssignDeviceToHomeRoom - cannot find home with id = '%s'", assignDeviceReq.HomeID)
		c.JSON(http.StatusNotFound, gin.H{"error": "Cannot find home id = " + assignDeviceReq.HomeID})
		return
	}
	// `roomID` must be a room of `home`
	var roomFound bool
	for _, val := range home.Rooms {
		if val.ID == roomObjID {
			roomFound = true
		}
	}
	if !roomFound {
		d.logger.Errorf("REST - PUT - PutAssignDeviceToHomeRoom - cannot find room with id = '%s'", assignDeviceReq.RoomID)
		c.JSON(http.StatusNotFound, gin.H{"error": "Cannot find room id = " + assignDeviceReq.RoomID})
		return
	}

	// fetch device to get MAC address for default name
	var deviceDoc models.Device
	err = d.collDevices.FindOne(c.Request.Context(), bson.M{"_id": deviceID}).Decode(&deviceDoc)
	if err != nil {
		d.logger.Errorf("REST - PUT - PutAssignDeviceToHomeRoom - cannot find device with id = '%s'", deviceID.Hex())
		c.JSON(http.StatusNotFound, gin.H{"error": "Cannot find device id = " + deviceID.Hex()})
		return
	}

	// use MAC address as default name if none provided
	deviceName := assignDeviceReq.Name
	if deviceName == "" {
		deviceName = deviceDoc.Mac
	}

	// start-session
	dbSession, err := d.client.StartSession()
	if err != nil {
		d.logger.Errorf("REST - PUT - PutAssignDeviceToHomeRoom - cannot start a db session %#v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "unknown error while trying to assign a device to a room"})
		return
	}
	// Defers ending the session after the transaction is committed or ended
	defer dbSession.EndSession(c.Request.Context())

	_, errTrans := dbSession.WithTransaction(c.Request.Context(), func(sessionCtx context.Context) (interface{}, error) {
		// Official `mongo-driver` documentation state: "callback may be run
		// multiple times during WithTransaction due to retry attempts, so it must be idempotent."

		// 4. remove device with id = `deviceID` from all rooms of profile's homes
		filterProfileHomes := bson.M{"_id": bson.M{"$in": profile.Homes}} // filter homes owned by the profile
		updateClean := bson.M{
			"$pull": bson.M{
				// using the `all positional operator` https://www.mongodb.com/docs/manual/reference/operator/update/positional-all/
				"rooms.$[].devices": deviceID,
			},
		}
		_, errClean := d.collHomes.UpdateMany(sessionCtx, filterProfileHomes, updateClean)
		if errClean != nil {
			d.logger.Errorf("REST - DELETE - PutAssignDeviceToHomeRoom - cannot remove device from all rooms, errClean = %#v", errClean)
			return nil, errClean
		}

		// 5. assign device with id = `deviceID` to room with id = `roomObjID` of home with id = `homeObjID`
		filterHome := bson.D{bson.E{Key: "_id", Value: homeObjID}}
		arrayFiltersRoom := bson.A{bson.M{"x._id": roomObjID}}
		opts := []options.Lister[options.UpdateOneOptions]{
			options.UpdateOne().SetArrayFilters(arrayFiltersRoom),
		}
		update := bson.M{
			"$addToSet": bson.M{
				"rooms.$[x].devices": deviceID,
			},
			"$set": bson.M{
				"rooms.$[x].modifiedAt": time.Now(),
				"modifiedAt":            time.Now(),
			},
		}
		_, errUpdate := d.collHomes.UpdateOne(sessionCtx, filterHome, update, opts...)
		if errUpdate != nil {
			d.logger.Errorf("REST - PUT - PutAssignDeviceToHomeRoom - cannot assign device to room, errUpdate = %#v", errUpdate)
			return nil, errUpdate
		}

		// 6. update the device name
		_, errName := d.collDevices.UpdateOne(sessionCtx,
			bson.M{"_id": deviceID},
			bson.M{"$set": bson.M{"name": deviceName}},
		)
		if errName != nil {
			d.logger.Errorf("REST - PUT - PutAssignDeviceToHomeRoom - cannot update device name, errName = %#v", errName)
		}
		return nil, errName
	}, options.Transaction().SetWriteConcern(writeconcern.Majority()))
	if errTrans != nil {
		d.logger.Errorf("REST - PUT - PutAssignDeviceToHomeRoom - cannot assign device to room in transaction, errTrans = %#v", errTrans)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "cannot assign device to room in DB"})
		return
	}

	d.logger.Infow("AUDIT - device assigned to room",
		"profileID", profileSession.ID.Hex(),
		"deviceID", deviceID.Hex(),
		"homeID", homeObjID.Hex(),
		"roomID", roomObjID.Hex(),
		"deviceName", deviceName,
	)
	c.JSON(http.StatusOK, gin.H{"message": "device has been assigned to room"})
}

// PutFeatureNotification updates whether notifications are silenced for one device feature.
func (d *Devices) PutFeatureNotification(c *gin.Context) {
	d.logger.Info("REST - PUT - PutFeatureNotification called")

	deviceID, err := bson.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		d.logger.Error("REST - PUT - PutFeatureNotification - wrong format of device 'id' path param")
		c.JSON(http.StatusBadRequest, gin.H{"error": "wrong format of device 'id' path param"})
		return
	}
	featureUUID := c.Param("featureUuid")
	if !utils.IsValidUUID(featureUUID) {
		d.logger.Error("REST - PUT - PutFeatureNotification - wrong format of feature UUID")
		c.JSON(http.StatusBadRequest, gin.H{"error": "wrong format of feature UUID"})
		return
	}

	var input UpdateFeatureNotificationReq
	if err = c.ShouldBindJSON(&input); err != nil {
		d.logger.Error("REST - PUT - PutFeatureNotification - Cannot bind request body", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request payload"})
		return
	}
	if input.NotificationSilenced == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "notificationSilenced must be a boolean"})
		return
	}

	profileSession, err := utils.GetProfileFromContext(c)
	if err != nil {
		d.logger.Error("REST - PUT - PutFeatureNotification - cannot find profile")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "cannot find profile"})
		return
	}

	var profile models.Profile
	err = d.collProfiles.FindOne(c.Request.Context(), bson.M{"_id": profileSession.ID}).Decode(&profile)
	if err != nil {
		d.logger.Error("REST - PUT - PutFeatureNotification - cannot find profile")
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot find profile"})
		return
	}
	if !utils.Contains(profile.Devices, deviceID) {
		d.logger.Error("REST - PUT - PutFeatureNotification - this device is not in your profile")
		c.JSON(http.StatusBadRequest, gin.H{"error": "device does not belong to profile"})
		return
	}

	var device models.Device
	err = d.collDevices.FindOne(c.Request.Context(), bson.M{"_id": deviceID}).Decode(&device)
	if err != nil {
		d.logger.Error("REST - PUT - PutFeatureNotification - cannot find device")
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot find device"})
		return
	}
	if !utils.IsValidUUID(device.UUID) {
		d.logger.Error("REST - PUT - PutFeatureNotification - invalid device UUID format")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Cannot update feature notification"})
		return
	}

	featureFound := false
	for _, feature := range device.Features {
		if feature.UUID == featureUUID {
			featureFound = true
			break
		}
	}
	if !featureFound {
		d.logger.Error("REST - PUT - PutFeatureNotification - cannot find feature")
		c.JSON(http.StatusBadRequest, gin.H{"error": "cannot find feature"})
		return
	}

	payloadJSON, err := json.Marshal(input)
	if err != nil {
		d.logger.Errorf("REST - PUT - PutFeatureNotification - cannot marshal online payload, err = %#v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Cannot update feature notification"})
		return
	}
	alarmsURL := d.alarmsByUUIDURL + url.PathEscape(device.UUID) + "/features/" + url.PathEscape(featureUUID) + "/notifications"
	if _, _, err = utils.Put(alarmsURL, payloadJSON); err != nil {
		d.logger.Errorf("REST - PUT - PutFeatureNotification - cannot update alarm notification preference = %#v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Cannot update feature notification"})
		return
	}

	d.logger.Infow("AUDIT - feature notification preference updated",
		"profileID", profileSession.ID.Hex(),
		"deviceID", deviceID.Hex(),
		"deviceUUID", device.UUID,
		"featureUUID", featureUUID,
		"notificationSilenced", input.NotificationSilenced,
	)
	c.JSON(http.StatusOK, gin.H{"message": "feature notification updated"})
}

func (d *Devices) deleteOnlineByUUIDService(urlOnline string) (int, string, error) {
	return utils.Delete(urlOnline)
}

func (d *Devices) deleteSensorFeature(device models.Device, feature models.Feature) error {
	d.logger.Debugw("REST - DELETE - DeleteDevices - removing sensor from sensor service",
		"deviceUUID", device.UUID,
		"featureUUID", feature.UUID,
		"featureName", feature.Name,
	)
	if !utils.IsValidUUID(device.UUID) || !utils.IsValidUUID(feature.UUID) {
		return fmt.Errorf(
			"REST - DELETE - DeleteDevices - invalid UUID format: device=%s, feature=%s",
			device.UUID,
			feature.UUID,
		)
	}

	sensorURL := d.sensorByUUIDURL +
		url.PathEscape(device.UUID) +
		"/features/" +
		url.PathEscape(feature.UUID)
	_, result, err := utils.Delete(sensorURL)
	if err != nil {
		d.logger.Errorf("REST - DELETE - DeleteDevices - cannot delete sensor from remote service = %#v", err)
		if re, ok := err.(*customerrors.ErrorWrapper); ok {
			d.logger.Errorf(
				"REST - DELETE - DeleteDevices - cannot delete sensor with status = %d, message = %s\n",
				re.Code,
				re.Message,
			)
		}
		return fmt.Errorf("delete sensor feature %s from device %s: %w", feature.UUID, device.UUID, err)
	}
	d.logger.Debugf("REST - DELETE - DeleteDevices - sensor delete result = %#v", result)
	return nil
}

func (d *Devices) deleteControllerFeature(ctx context.Context, device models.Device, feature models.Feature) error {
	d.logger.Debugw("REST - DELETE - DeleteDevices - removing controller from api-devices",
		"deviceUUID", device.UUID,
		"featureUUID", feature.UUID,
		"featureName", feature.Name,
	)
	if !utils.IsValidUUID(device.UUID) || !utils.IsValidUUID(feature.UUID) {
		return fmt.Errorf(
			"REST - DELETE - DeleteDevices - invalid UUID format: device=%s, feature=%s",
			device.UUID,
			feature.UUID,
		)
	}

	securityDialOption, _, err := utils.BuildSecurityDialOption()
	if err != nil {
		d.logger.Errorf("REST - DELETE - DeleteDevices - cannot build gRPC security dial option: %#v", err)
		return fmt.Errorf("build api-devices gRPC security dial option: %w", err)
	}
	conn, err := grpc.NewClient(d.grpcTarget, securityDialOption)
	if err != nil {
		d.logger.Errorf("REST - DELETE - DeleteDevices - cannot connect to api-devices gRPC: %#v", err)
		return fmt.Errorf("connect to api-devices gRPC: %w", err)
	}
	defer conn.Close()

	client := devicepb.NewDeviceClient(conn)
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	response, err := client.DeleteValue(ctx, &devicepb.DeleteValueRequest{
		DeviceUuid:  device.UUID,
		FeatureUuid: feature.UUID,
	})
	if err != nil {
		if grpcStatus, ok := status.FromError(err); ok {
			d.logger.Errorw("REST - DELETE - DeleteDevices - DeleteValue failed",
				"code", grpcStatus.Code().String(),
				"message", grpcStatus.Message(),
				"target", d.grpcTarget,
			)
		} else {
			d.logger.Errorf("REST - DELETE - DeleteDevices - DeleteValue failed: %#v", err)
		}
		return fmt.Errorf("delete controller feature %s from device %s: %w", feature.UUID, device.UUID, err)
	}
	if !isSuccessfulDeviceDeleteResponseStatus(response.GetStatus()) {
		d.logger.Errorf(
			"REST - DELETE - DeleteDevices - DeleteValue returned status = %s, message = %s",
			response.GetStatus(),
			response.GetMessage(),
		)
		return fmt.Errorf("delete controller feature %s from device %s returned status %s", feature.UUID, device.UUID, response.GetStatus())
	}
	return nil
}

func (d *Devices) deleteOnlineFeature(device models.Device, feature models.Feature) error {
	d.logger.Debug("REST - DELETE - DeleteDevices - removing online sensor from alarm-api service")
	if !utils.IsValidUUID(device.UUID) || !utils.IsValidUUID(feature.UUID) {
		return fmt.Errorf(
			"REST - DELETE - DeleteDevices - invalid UUID format: device=%s, feature=%s",
			device.UUID,
			feature.UUID,
		)
	}

	onlineURL := d.onlineByUUIDURL +
		url.PathEscape(device.UUID) +
		"/features/" +
		url.PathEscape(feature.UUID)
	_, result, err := d.deleteOnlineByUUIDService(onlineURL)
	if err != nil {
		d.logger.Errorf("REST - DELETE - DeleteDevices - cannot delete online from remote service = %#v", err)
		if re, ok := err.(*customerrors.ErrorWrapper); ok {
			d.logger.Errorf(
				"REST - DELETE - DeleteDevices - cannot delete online with status = %d, message = %s\n",
				re.Code,
				re.Message,
			)
		}
		return fmt.Errorf("delete online feature %s from device %s: %w", feature.UUID, device.UUID, err)
	}
	d.logger.Debugf("REST - DELETE - DeleteDevices - online delete result = %#v", result)
	return nil
}

func (d *Devices) deleteAlarmFeature(device models.Device, feature models.Feature) error {
	d.logger.Debug("REST - DELETE - DeleteDevices - removing feature alarms from alarm-api service")
	if !utils.IsValidUUID(device.UUID) || !utils.IsValidUUID(feature.UUID) {
		return fmt.Errorf(
			"REST - DELETE - DeleteDevices - invalid UUID format: device=%s, feature=%s",
			device.UUID,
			feature.UUID,
		)
	}

	alarmsURL := d.alarmsByUUIDURL +
		url.PathEscape(device.UUID) +
		"/features/" +
		url.PathEscape(feature.UUID)
	_, result, err := utils.Delete(alarmsURL)
	if err != nil {
		d.logger.Errorf("REST - DELETE - DeleteDevices - cannot delete alarms from remote service = %#v", err)
		if re, ok := err.(*customerrors.ErrorWrapper); ok {
			d.logger.Errorf(
				"REST - DELETE - DeleteDevices - cannot delete alarms with status = %d, message = %s\n",
				re.Code,
				re.Message,
			)
		}
		return fmt.Errorf("delete alarms feature %s from device %s: %w", feature.UUID, device.UUID, err)
	}
	d.logger.Debugf("REST - DELETE - DeleteDevices - alarm delete result = %#v", result)
	return nil
}

func isSuccessfulDeviceDeleteResponseStatus(status string) bool {
	return status == "" || status == "200"
}
