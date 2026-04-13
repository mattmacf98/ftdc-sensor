package ftdcsensor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.viam.com/rdk/ftdc"

	sensor "go.viam.com/rdk/components/sensor"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/resource"
)

var (
	FtdcSensor       = resource.NewModel("mattmacf", "ftdc-sensor", "ftdc-sensor")
	errUnimplemented = errors.New("unimplemented")
)

func init() {
	resource.RegisterComponent(sensor.API, FtdcSensor,
		resource.Registration[sensor.Sensor, *Config]{
			Constructor: newFtdcSensorFtdcSensor,
		},
	)
}

type Config struct {
	FTDCDirectory  *string  `json:"ftdc_directory"`
	MetricsRegexes []string `json:"metrics_regexes"`
}

// Validate ensures all parts of the config are valid and important fields exist.
// Returns three values:
//  1. Required dependencies: other resources that must exist for this resource to work.
//  2. Optional dependencies: other resources that may exist but are not required.
//  3. An error if any Config fields are missing or invalid.
//
// The `path` parameter indicates
// where this resource appears in the machine's JSON configuration
// (for example, "components.0"). You can use it in error messages
// to indicate which resource has a problem.
func (cfg *Config) Validate(path string) ([]string, []string, error) {
	// Add config validation code here
	return nil, nil, nil
}

type ftdcSensorFtdcSensor struct {
	resource.AlwaysRebuild

	name resource.Name

	logger         logging.Logger
	cfg            *Config
	ftdcDirectory  string
	metricsRegexes []string

	cancelCtx  context.Context
	cancelFunc func()
}

func newFtdcSensorFtdcSensor(ctx context.Context, deps resource.Dependencies, rawConf resource.Config, logger logging.Logger) (sensor.Sensor, error) {
	conf, err := resource.NativeConfig[*Config](rawConf)
	if err != nil {
		return nil, err
	}

	return NewFtdcSensor(ctx, deps, rawConf.ResourceName(), conf, logger)

}

func NewFtdcSensor(ctx context.Context, deps resource.Dependencies, name resource.Name, conf *Config, logger logging.Logger) (sensor.Sensor, error) {

	cancelCtx, cancelFunc := context.WithCancel(context.Background())

	service := &ftdcSensorFtdcSensor{
		name:       name,
		cancelCtx:  cancelCtx,
		cancelFunc: cancelFunc,
		logger:     logger,
	}
	if conf.FTDCDirectory != nil {
		service.ftdcDirectory = *conf.FTDCDirectory
	}
	if conf.MetricsRegexes != nil {
		service.metricsRegexes = conf.MetricsRegexes
	}

	if service.ftdcDirectory == "" {
		home, homeOk := os.LookupEnv("VIAM_HOME")
		part, partOk := os.LookupEnv("VIAM_MACHINE_PART_ID")
		if !homeOk || !partOk {
			return nil, fmt.Errorf(
				"FTDC directory unknown. Configuration is empty and the home/part id env variables are unset. HomeSet? %v PartSet? %v",
				homeOk, partOk)
		}
		service.ftdcDirectory = filepath.Join(home, "diagnostics.data", part)
	}
	logger.Debug("FTDCDir:", service.ftdcDirectory)

	return service, nil
}

func (s *ftdcSensorFtdcSensor) getDatums() ([]ftdc.FlatDatum, int64, error) {
	var mostRecentFtdcFile *fs.FileInfo
	err := filepath.Walk(s.ftdcDirectory, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			return nil
		}

		s.logger.Debug("Path:", path, "Timestamp:", info.ModTime())
		if !strings.HasSuffix(path, ".ftdc") {
			return nil
		}

		if mostRecentFtdcFile == nil || info.ModTime().Compare((*mostRecentFtdcFile).ModTime()) > 0 {
			mostRecentFtdcFile = &info
		}

		return nil
	})
	if err != nil {
		return nil, 0, fmt.Errorf("Error walking ftdc directory. Err: %w", err)
	}

	if mostRecentFtdcFile == nil {
		return nil, 0, fmt.Errorf("No ftdc files found. Directory: %v", s.ftdcDirectory)
	}

	absoluteFilepath := filepath.Join(s.ftdcDirectory, (*mostRecentFtdcFile).Name())
	reader, err := os.Open(absoluteFilepath)
	if err != nil {
		return nil, 0, fmt.Errorf("Error opening ftdc file. File: %v Err: %w", absoluteFilepath, err)
	}

	datums, lastTimestampNanos, err := ftdc.ParseWithLogger(reader, s.logger)
	if err != nil {
		// We are reading a file that can be concurrently written to. Errors are expected.
		s.logger.Infof("Error reading file. Num datums: %v LastTimestamp: %v Err:",
			len(datums), lastTimestampNanos, err)
	}

	return datums, lastTimestampNanos, nil
}

func getReading(datum ftdc.FlatDatum, metricName string) ftdc.Reading {
	for _, reading := range datum.Readings {
		if strings.HasSuffix(reading.MetricName, metricName) {
			return reading
		}
	}

	return ftdc.Reading{}
}

func (s *ftdcSensorFtdcSensor) Name() resource.Name {
	return s.name
}

// TODO: optimize so we first get just the metrics we are interested in and create a map for quick lookups
func (s *ftdcSensorFtdcSensor) doesMetricMatchRegex(metricName string) bool {
	for _, regex := range s.metricsRegexes {
		if match, err := regexp.MatchString(regex, metricName); err == nil && match {
			return true
		}
	}
	return false
}

func (s *ftdcSensorFtdcSensor) Readings(ctx context.Context, extra map[string]interface{}) (map[string]interface{}, error) {
	allDatums, lastTimestampNanos, err := s.getDatums()
	if err != nil {
		return nil, err
	}
	_ = lastTimestampNanos

	mostRecentDatum := allDatums[len(allDatums)-1]
	readings := NewTrie()
	for _, reading := range mostRecentDatum.Readings {
		if !s.doesMetricMatchRegex(reading.MetricName) {
			continue
		}
		// TODO: mql for data dashboarddid not like colons and dots in metric name, it would be nicer to fix on the UI side asp instead of handling here.
		cleanedMetricName := strings.ReplaceAll(reading.MetricName, ":", ".")
		parts := strings.Split(cleanedMetricName, ".")
		readings.Insert(parts, reading.Value)
	}

	return readings.ToJson(), nil
}

func (s *ftdcSensorFtdcSensor) getMetricNames() []string {
	allDatums, lastTimestampNanos, err := s.getDatums()
	if err != nil {
		return nil
	}
	_ = lastTimestampNanos

	mostRecentDatum := allDatums[len(allDatums)-1]
	metricNames := []string{}
	for _, reading := range mostRecentDatum.Readings {
		metricNames = append(metricNames, reading.MetricName)
	}
	return metricNames
}

func (s *ftdcSensorFtdcSensor) DoCommand(ctx context.Context, cmd map[string]interface{}) (map[string]interface{}, error) {
	if cmd["command"] == "get_metric_names" {
		return map[string]interface{}{
			"metric_names": s.getMetricNames(),
		}, nil
	}
	return nil, fmt.Errorf("not implemented")
}

func (s *ftdcSensorFtdcSensor) Status(ctx context.Context) (map[string]interface{}, error) {
	return nil, fmt.Errorf("not implemented")
}

func (s *ftdcSensorFtdcSensor) Close(context.Context) error {
	// Put close code here
	s.cancelFunc()
	return nil
}
