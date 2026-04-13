package ftdcsensor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
	FTDCDirectory *string `json:"ftdc_directory"`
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

	logger        logging.Logger
	cfg           *Config
	ftdcDirectory string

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

func replaceExplicit(
	inp []ftdc.FlatDatum, numeratorStr, denominatorStr, computedField string, windowSecs int, logger logging.Logger,
) {
	matchingNums := []string{}
	matchingDens := []string{}
	for _, reading := range inp[0].Readings {
		if strings.HasSuffix(reading.MetricName, numeratorStr) {
			matchingNums = append(matchingNums, reading.MetricName)
		}

		if strings.HasSuffix(reading.MetricName, denominatorStr) {
			matchingDens = append(matchingDens, reading.MetricName)
		}
	}

	if len(matchingNums) != len(matchingDens) {
		logger.Warnf("Unmatched explicit numerators/denominators. Num: %v Den: %v Matched Nums: %v Matched Dens: %v",
			numeratorStr, denominatorStr, matchingNums, matchingDens)
		return
	}

	for idx, fqNumerator := range matchingNums {
		fqDenominator := matchingDens[idx]

		// `metricIdentifier` is expected to be of the form `rdk.foo_module.`. Leave the trailing
		// dot as we would be about to re-add it.
		metricIdentifier := strings.TrimSuffix(fqNumerator, numeratorStr)
		// E.g: `rdk.foo_module.User CPU%'.
		graphName := fmt.Sprint(metricIdentifier, computedField)

		logger.Debugf("Zipping. FQNumerator: %v FQDenominator: %v GraphName: %v",
			fqNumerator, fqDenominator, graphName)

		numerators := make([]float32, len(inp))
		denominators := make([]float32, len(inp))
		for idx, datum := range inp {
			numerators[idx] = getReading(datum, fqNumerator).Value
			denominators[idx] = getReading(datum, fqDenominator).Value
		}

		for idx, nowNumerator := range numerators {
			if idx-windowSecs < 0 {
				inp[idx].Readings = append(inp[idx].Readings,
					ftdc.Reading{MetricName: graphName, Value: 0.0})
				continue
			}

			numerator := nowNumerator - numerators[idx-windowSecs]
			denominator := denominators[idx] - denominators[idx-windowSecs]
			inp[idx].Readings = append(inp[idx].Readings,
				ftdc.Reading{MetricName: graphName, Value: numerator / denominator})
		}
	}
}

func replaceImplicit(
	inp []ftdc.FlatDatum, numeratorStr, computedField string, windowSecs int, logger logging.Logger,
) {
	matchingNums := []string{}
	for _, reading := range inp[0].Readings {
		if strings.HasSuffix(reading.MetricName, numeratorStr) {
			matchingNums = append(matchingNums, reading.MetricName)
		}
	}

	for _, fqNumerator := range matchingNums {
		// `metricIdentifier` is expected to be of the form `rdk.foo_module.`. Leave the trailing
		// dot as we would be about to re-add it.
		metricIdentifier := strings.TrimSuffix(fqNumerator, numeratorStr)
		// E.g: `rdk.foo_module.User CPU%'.
		graphName := fmt.Sprint(metricIdentifier, computedField)
		logger.Debugf("Zipping. FQNumerator: %v GraphName: %v",
			fqNumerator, graphName)

		numerators := make([]float64, len(inp))
		denominators := make([]float64, len(inp))
		for idx, datum := range inp {
			numerators[idx] = float64(getReading(datum, fqNumerator).Value)
			denominators[idx] = float64(datum.Time)
		}

		logger.Infof("Metric: %v Numerators: %v", graphName, numerators)
		logger.Infof("Metric: %v Denominators: %v", graphName, denominators)
		for idx, nowNumerator := range numerators {
			if idx-windowSecs < 0 {
				inp[idx].Readings = append(inp[idx].Readings,
					ftdc.Reading{MetricName: graphName, Value: 0.0})
				continue
			}

			numerator := nowNumerator - numerators[idx-windowSecs]
			// Nanos -> Seconds
			denominator := (denominators[idx] - denominators[idx-windowSecs]) / 1e9
			logger.Infof("Graph: %v Num: %v Den: %v", graphName, numerator, denominator)
			inp[idx].Readings = append(inp[idx].Readings,
				ftdc.Reading{MetricName: graphName, Value: float32(numerator / denominator)})
		}
	}
}

func (s *ftdcSensorFtdcSensor) Name() resource.Name {
	return s.name
}

func (s *ftdcSensorFtdcSensor) Readings(ctx context.Context, extra map[string]interface{}) (map[string]interface{}, error) {
	allDatums, lastTimestampNanos, err := s.getDatums()
	if err != nil {
		return nil, err
	}
	_ = lastTimestampNanos

	mostRecentDatum := allDatums[len(allDatums)-1]
	readings := make(map[string]interface{})
	for _, reading := range mostRecentDatum.Readings {
		readings[reading.MetricName] = reading.Value
	}

	return readings, nil
}

func (s *ftdcSensorFtdcSensor) DoCommand(ctx context.Context, cmd map[string]interface{}) (map[string]interface{}, error) {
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
