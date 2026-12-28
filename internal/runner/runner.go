package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/projectdiscovery/chaos-client/pkg/chaos"
	"github.com/projectdiscovery/gologger"
)

// RunEnumeration runs the enumeration for Chaos client
func RunEnumeration(opts *Options) {
	client := chaos.New(opts.APIKey)

	if opts.Count {
		resp, err := client.GetStatistics(&chaos.GetStatisticsRequest{
			Domain: opts.Domain,
		})
		if err != nil {
			gologger.Fatal().Msgf("Could not get statistics: %s\n", err)
		}
		gologger.Silent().Msgf("%d\n", resp.Subdomains)
		return
	}

	outputWriters := []io.Writer{os.Stdout}
	if opts.Output != "" {
		var err error
		opts.outputFile, err = os.Create(opts.Output)
		if err != nil {
			gologger.Fatal().Msgf("Could not create file %s for %s: %s\n", opts.Output, opts.Domain, err)
		}
		defer func() { _ = opts.outputFile.Close() }()
		outputWriters = append(outputWriters, opts.outputFile)
	}
	opts.outputWriter = io.MultiWriter(outputWriters...)

	if opts.Domain != "" {
		if opts.BBQ {
			processBBQDomain(client, opts)
		} else {
			processDomain(client, opts)
		}
	}

	if opts.hasStdin() || opts.DomainsFile != "" {
		processList(client, opts)
	}
}

func processDomain(client *chaos.Client, opts *Options) {
	req := &chaos.SubdomainsRequest{Domain: opts.Domain}
	if opts.JSONOutput {
		req.OutputFormat = "json"
	}
	writeFailed := false
	for item := range client.GetSubdomains(req) {
		if item.Error != nil {
			gologger.Error().Msgf("Could not get subdomains for %s: %s\n", opts.Domain, item.Error)
			continue
		}
		if writeFailed {
			if opts.JSONOutput && item.Reader != nil {
				if c, ok := (*item.Reader).(io.Closer); ok {
					_ = c.Close()
				}
			}
			continue
		}
		if opts.OnResult != nil {
			opts.OnResult(item)
		}
		if opts.JSONOutput {
			if err := writeJSONLine(opts.outputWriter, *item.Reader); err != nil {
				gologger.Error().Msgf("Could not write JSON results for %s: %s\n", opts.Domain, err)
				writeFailed = true
			}
		} else {
			if err := writeSubdomain(opts, item.Subdomain); err != nil {
				gologger.Error().Msgf("Could not write results to file %s for %s: %s\n", opts.Output, opts.Domain, err)
				writeFailed = true
			}
		}
	}
}

// writeSubdomain prints a subdomain to stdout and, when an output file is set, writes it to that file.
func writeSubdomain(opts *Options, subdomain string) error {
	if subdomain == "" {
		return nil
	}
	gologger.Silent().Msgf("%s.%s\n", subdomain, opts.Domain)
	if opts.Output != "" {
		// stdout already got the line above, so write to the file only
		_, err := fmt.Fprintf(opts.outputFile, "%s.%s\n", subdomain, opts.Domain)
		return err
	}
	return nil
}

// writeJSONLine writes one JSON value followed by a single newline.
func writeJSONLine(w io.Writer, r io.Reader) error {
	// The reader is an API response body; release it once it is consumed.
	if c, ok := r.(io.Closer); ok {
		defer func() { _ = c.Close() }()
	}
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "%s\n", bytes.TrimRight(buf.Bytes(), "\r\n"))
	return err
}

func processBBQDomain(client *chaos.Client, opts *Options) {
	req := &chaos.SubdomainsRequest{Domain: opts.Domain}
	if opts.JSONOutput {
		req.OutputFormat = "json"
	}
	var outputLine string
	for item := range client.GetBBQSubdomains(req) {
		if item.Error != nil {
			gologger.Error().Msgf("Could not get subdomains: %s\n", item.Error)
			break
		}
		if opts.OnResult != nil {
			opts.OnResult(item)
		}
		var bbqdata chaos.BBQData
		if opts.JSONOutput {
			if err := writeJSONLine(opts.outputWriter, *item.Reader); err != nil {
				gologger.Error().Msgf("Could not write JSON results for %s: %s\n", opts.Domain, err)
				break
			}
		} else {
			if err := json.Unmarshal(item.Data, &bbqdata); err != nil {
				gologger.Error().Msgf("Could not unmarshal response: %s\n", err)
				break
			}
			// filters
			if !applyFilter(&bbqdata, opts.filter) {
				continue
			}
			outputLine = fmt.Sprint(extractOutput(&bbqdata, opts.filter))
			if outputLine != "" {
				_, err := fmt.Fprintf(opts.outputWriter, "%s\n", outputLine)
				if err != nil {
					gologger.Error().Msgf("Could not write results to file %s for %s: %s\n", opts.Output, opts.Domain, err)
					break
				}
			}
		}
	}
}

func processList(client *chaos.Client, opts *Options) {
	var file *os.File
	var err error

	if opts.hasStdin() {
		file = os.Stdin
	}
	if opts.DomainsFile != "" {
		file, err = os.Open(opts.DomainsFile)
	}
	if err != nil {
		gologger.Fatal().Msgf("Could not read domain list: %s\n", err)
	}
	if file != os.Stdin {
		defer func() { _ = file.Close() }()
	}

	in := bufio.NewScanner(file)
	for in.Scan() {
		// a CRLF list or a blank line must not become part of the request URL
		opts.Domain = strings.TrimSpace(in.Text())
		if opts.Domain == "" {
			continue
		}
		if opts.BBQ {
			processBBQDomain(client, opts)
		} else {
			processDomain(client, opts)
		}
	}
	if err := in.Err(); err != nil {
		gologger.Error().Msgf("Could not read domain list: %s\n", err)
	}
}
