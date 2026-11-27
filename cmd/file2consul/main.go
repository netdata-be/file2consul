/*
	file2console-dumb.go

Most simple / dumb version of saving lines from specified input file to consul.
Not recomended but it can help validate consul is responding correctly
*/
package main

import (
	"bufio"
	"fmt"

	"github.com/joeatbayes/file2consul/internal/jutil"

	//"net/http"
	"os"
	"sort"
	"strings"

	//"time"
	"path/filepath"
)

// Parse a simple key value properties file
// adding the values and keys found to the target
// dictionary.  Using a supplied dictionary because
// the intent is to call it with multiple files and
// interpolate the results. Returns the number of errors found; the
// caller must not write anything to Consul when it is not zero.
func loadFileAsDict(inFiName string, target map[string]string, pargs *jutil.ParsedCommandArgs, doInterpolate bool) int {
	errCnt := 0
	start := jutil.Nowms()
	verboseFlg := pargs.Exists("verbose")
	inFile, err := os.Open(inFiName)
	if err != nil {
		fmt.Println("ERROR: loadFileAsDict opening input file ", inFiName, " err=", err)
		return 1
	}
	defer inFile.Close()
	scanner := bufio.NewScanner(inFile)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024) // allow long lines
	printLinesFlg := pargs.Exists("printlines")
	if verboseFlg {
		fmt.Println("loadFileAsDict ", inFiName, "doInterpolate=", doInterpolate)
	}
	lineCnt := 0
	lastKey := ""
	for scanner.Scan() {
		aline := scanner.Text()
		lineCnt++
		aline = strings.TrimSpace(aline)
		if printLinesFlg {
			fmt.Println("#", lineCnt, "\t", aline)
		}
		if len(aline) <= 0 {
			continue
		}

		if strings.HasPrefix(aline, "#") {
			continue
		}

		if strings.HasPrefix(aline, "+") && (len(aline) > 1) && (lastKey > "") {
			appendVal := strings.TrimSpace(aline[1:])
			target[lastKey] = target[lastKey] + "\t" + pargs.Interpolate(appendVal)
			continue
		}

		arr := strings.SplitN(aline, "=", 2)
		if len(arr) != 2 {
			fmt.Println("NOTE: line#", lineCnt, "fails split on = test", " line=", aline)
			continue
		}
		var aKey string
		var aVal string
		if doInterpolate {
			aKey = pargs.Interpolate(arr[0])
			aVal = pargs.Interpolate(arr[1])
		} else {
			aKey = arr[0]
			aVal = arr[1]
		}
		aKey = strings.TrimSpace(aKey)
		aVal = strings.TrimSpace(aVal)
		target[aKey] = aVal
		if strings.HasPrefix(aVal, "@") {
			//  If first character of the values starts with @
			//  then attempt to load the contents of that file
			//  and replace the value with those contents.
			currDir := filepath.Dir(inFiName)
			reqPath := aVal[1:]
			newPath := currDir + "/" + reqPath
			if verboseFlg {
				fmt.Println("Attempt to load referenced File requested=", aVal, " derivedName=", newPath)
			}
			if jutil.IsDirectory(newPath) {
				fmt.Println("ERROR: loadFileAsDict: Included File can not be directory requested=", newPath)
				errCnt++
			} else if jutil.Exists(newPath) {
				dat, err := os.ReadFile(newPath)
				if err != nil {
					fmt.Println("ERROR: loadFileAsDict: Error reading referenced file=", newPath, " err=", err)
					errCnt++
				} else {
					aVal = string(dat)
					if verboseFlg {
						fmt.Println("loadFileAsDict: Loaded ", len(dat), " bytes from referenced file=", newPath)
					}
					aVal = pargs.Interpolate(aVal) // want the fully interpolated value override for the print.
					target[aKey] = aVal
				}
			} else {
				fmt.Println("ERROR: loadFileAsDict Can not find referenced file requested=", aVal, " derivedName=", newPath)
				errCnt++
			}
		} // include file

		lastKey = aKey
		if verboseFlg {
			fmt.Println("key=", aKey, " val=", aVal)
		}
	}
	if err := scanner.Err(); err != nil {
		fmt.Println("ERROR: loadFileAsDict reading ", inFiName, " err=", err)
		errCnt++
	}
	if verboseFlg {
		jutil.Elap("loadFileAsDict "+inFiName, start, jutil.Nowms())
	}
	return errCnt
}

func selfInterpolate(dict map[string]string) {
	pargs := jutil.CreateArgsFromMap(dict)
	for key, value := range dict {
		newKey := pargs.Interpolate(key)
		dict[newKey] = pargs.Interpolate(value)
		if key != newKey {
			delete(dict, key)
		}
	}
}

func loadInFiles(inPaths []string, pargs *jutil.ParsedCommandArgs, doInterpolate bool) (map[string]string, int) {
	errCnt := 0
	verboseFlg := pargs.Exists("verbose")
	start := jutil.Nowms()
	inDict := make(map[string]string) // Stores out built up set of config parameters
	// Load all the specified paths into the dictionary
	for i, apath := range inPaths {
		if verboseFlg {
			fmt.Println("Process Path=", apath, "ndx=", i)
		}
		if !(jutil.Exists(apath)) {
			fmt.Println("ERROR: input path does not exist", apath)
			errCnt++
			continue
		}

		if jutil.IsDirectory(apath) {
			files, err := os.ReadDir(apath)
			if err != nil {
				fmt.Println("ERROR: could not read dir ", apath, " error=", err)
				errCnt++
				continue
			}

			for _, f := range files {
				fName := apath + "/" + f.Name()
				if verboseFlg {
					fmt.Println("  Process File=", fName)
				}
				errCnt += loadFileAsDict(fName, inDict, pargs, doInterpolate)
			}
		} else {
			// process path as simple input file
			errCnt += loadFileAsDict(apath, inDict, pargs, doInterpolate)
		}
	} // for paths
	jutil.Elap("Load all files", start, jutil.Nowms())
	return inDict, errCnt
}

// Create log file entry for the current run showing variables saved to consul
// along with details of the run.
func logChangedItems(sdict map[string]string, fiName string, pargs *jutil.ParsedCommandArgs) {
	//verboseFlg := pargs.Exists("verbose")
}

// saveValuesToConsul reads the current state of all relevant keys in one
// recursive GET (including their ModifyIndex), prints a diff of what will
// change and writes only the changed keys using check-and-set transactions
// (up to 64 keys per HTTP request) over a re-used keep-alive connection.
// Returns false when one or more keys could not be written.
func saveValuesToConsul(sdict map[string]string, serverURI string, pargs *jutil.ParsedCommandArgs, dp *jutil.DiffPrinter) bool {
	verboseFlg := pargs.Exists("verbose")
	dryRun := pargs.Exists("dryrun")
	start := jutil.Nowms()
	client := jutil.NewConsulClient(serverURI, pargs.Sval("dc", ""))

	keys := make([]string, 0, len(sdict))
	for k := range sdict {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	prefix := pargs.Sval("prefix", jutil.CommonKeyPrefix(keys))
	if verboseFlg {
		fmt.Println("saveValuesToConsul ", serverURI, " numItems=", len(sdict), " readPrefix=", prefix)
	}

	current, err := client.GetTree(prefix)
	if err != nil {
		fmt.Println("ERROR: reading current values from", serverURI, " err=", err)
		return false
	}

	fmt.Printf("\n=== %s ===\n", serverURI)
	var writes []jutil.KVWrite
	var adopted []string
	added, changed, drifted := 0, 0, 0
	for _, k := range keys {
		newVal := sdict[k]
		cur, exists := current[k]
		switch {
		case !exists:
			dp.Added(k, newVal)
			writes = append(writes, jutil.KVWrite{Key: k, Value: newVal, Index: 0})
			added++
		case cur.Value != newVal:
			note := fmt.Sprintf("(config changed, ModifyIndex %d)", cur.ModifyIndex)
			if !cur.Managed() {
				// Value in Consul was not written by file2consul: someone
				// edited it manually (or it predates file2consul tracking).
				note = fmt.Sprintf("(DRIFT: modified outside file2consul, ModifyIndex %d)", cur.ModifyIndex)
				drifted++
			} else {
				changed++
			}
			dp.Changed(k, cur.Value, newVal, note)
			writes = append(writes, jutil.KVWrite{Key: k, Value: newVal, Index: cur.ModifyIndex})
		case !cur.Managed():
			// Same value but not (yet) fingerprinted, e.g. first run with
			// this version or a manual write of the identical value.
			// Re-write it so future manual edits can be detected.
			adopted = append(adopted, k)
			writes = append(writes, jutil.KVWrite{Key: k, Value: newVal, Index: cur.ModifyIndex})
		}
	}
	unchanged := len(keys) - added - changed - drifted
	if len(adopted) > 0 && verboseFlg {
		fmt.Println("NOTE: start tracking (value unchanged):", adopted)
	}
	fmt.Printf("Plan: %d to add, %d changed in config, %d drifted (manual edit in Consul, will be restored), %d unchanged", added, changed, drifted, unchanged)
	if len(adopted) > 0 {
		fmt.Printf(" (%d of which get a tracking fingerprint)", len(adopted))
	}
	fmt.Println()

	ok := true
	if len(writes) == 0 {
		fmt.Println("NOTE: Consul is up to date, nothing to write")
	} else if dryRun {
		fmt.Println("NOTE: -dryrun specified, nothing written")
	} else {
		res, err := client.WriteCAS(writes)
		if res != nil {
			fmt.Printf("Wrote %d keys in %d transaction(s)\n", len(res.Written), res.Requests)
			conflictKeys := make([]string, 0, len(res.Conflicts))
			for k := range res.Conflicts {
				conflictKeys = append(conflictKeys, k)
			}
			sort.Strings(conflictKeys)
			for _, k := range conflictKeys {
				fmt.Println("ERROR: not written key=", k, " reason=", res.Conflicts[k])
				ok = false
			}
		}
		if err != nil {
			fmt.Println("ERROR: writing to", serverURI, " err=", err)
			ok = false
		}
	}
	jutil.Elap("Save Values to Consul "+serverURI, start, jutil.Nowms())
	return ok
}

func saveValuesToConsuls(sdict map[string]string, serverURIs []string, pargs *jutil.ParsedCommandArgs) bool {
	dp := jutil.NewDiffPrinter(pargs.Exists("nocolor"))
	ok := true
	for _, serverURI := range serverURIs {
		if !saveValuesToConsul(sdict, serverURI, pargs, dp) {
			ok = false
		}
	}
	return ok
}

func main() {
	start := jutil.Nowms()
	args := os.Args
	pargs := jutil.ParseCommandLine(args)

	if len(args) < 2 { // || (pargs.Exists("h")) || (pargs.Exists("help")) {
		msg := `EXAMPLE
  file2consul -ENV=DEMO -COMPANY=ABC -APPNAME=file2consul-dumb -IN=data/config/simple/template::data/config/simple/prod::data/config/simple/uat::data/config/simple/joes-dev.prop.txt -uri=http://127.0.0.1:8500 -dryrun

  
   -IN=name of input parameter file or directory
       If named resource is directory will process all 
	   files in that directory.    Multiple inputs
	   can be specified seprated by ;.  Each input set
	   will be processed in order with any duplicate 
	   keys in subsequent files overriding those 
	   previously defined for the same key.   This 
	   provides a simple form of inheritance where
	   only the values that change between enviornment
	   need to be listed while the rest can be inherited
	   from a common parent.  If not specified defaults
	   to data/config/simple/basic
	  

   -URI=uri to reach consul server.   
        If seprated by ; will save to each server listed
		defaults to http://127.0.0.1:8500 if not specified
		
   Only changed keys are written. The current state is read
     from consul in one request per server and compared; keys
     edited manually in consul (detected via a fingerprint in
     the consul Flags field) are reported as DRIFT and restored.
     Writes are check-and-set on ModifyIndex, batched up to 64
     keys per /v1/txn request. -CACHE is deprecated and ignored.

   -PATHDELIM =  Delimiter to use when splitting list of 
     files, paths or URI for fields like -URI, -IN.   Defaults
	 to :: when not set.
	       
   -PRINTLINES when this value is specified the
     system will print every input line as it is read
     to help in diagnostics.
     
   -VERBOSE When this value is specified the system 
     will print additional details about values as 
     they are set or re-set during the run.

   -SELFINTERPOLATE Also use loaded properties for interpolation.
     This is performed after inheritance allowing the creation of
     placeholders in one input replaced from another input file.
     Command line values take precedence.

     logdir=/var/logs/{env}      in file 1
     env=test                    in file 2
     logpath={logdir}/{appname}  in file 3
     appname=myapp               in file 4 or command line
        --> logpath=/var/logs/test/myapp
	
   -DC  when set this value is passed to the data
     center attribute in the PUT call to consul.

   -DRYRUN Read the current values from consul and print
     the diff (old / new) but do not write anything.

   -PREFIX Key prefix used for the single recursive read of
     the current consul state. Defaults to the longest common
     folder of all keys being written.

   -NOCOLOR Disable coloured diff output (also honours NO_COLOR).

		
   -appname = variable used for interpolation
   -env =  variable used for interpolation
   -company = variable used for interpolation
   -appname = varabile used for interpolation

   other named parameters are treated in interpolated values
   Most common error is forgetting - as prefix for named parms			
		 -`
		fmt.Println(msg)
	}

	pathDelim := pargs.Sval("pathdelim", "::")
	inPaths := strings.Split(pargs.Sval("in", "data/config/simple/basic"), pathDelim)
	serverURIStr := pargs.Sval("uri", "http://127.0.0.1:8500") // need the basic string to support the NONE check
	serverURIs := strings.Split(serverURIStr, pathDelim)
	serverURIStrFlgChk := strings.ToUpper(serverURIStr)
	if pargs.Exists("cache") {
		fmt.Println("NOTE: -CACHE is deprecated and ignored; the delta is now computed against the live Consul state")
	}
	verboseFlg := pargs.Exists("verbose")
	saveReadable := pargs.Interpolate(pargs.Sval("savereadable", "NONE"))
	if verboseFlg {
		fmt.Println("pathDelim=", pathDelim, " inPaths=", inPaths, " consul server URI=", serverURIs)
	}
	inDict, loadErrs := loadInFiles(inPaths, pargs, true)
	if loadErrs > 0 {
		fmt.Println("ERROR:", loadErrs, "error(s) while reading the input files; nothing written to Consul")
		os.Exit(1)
	}
	if pargs.Exists("selfinterpolate") {
		selfInterpolate(inDict)
	}
	if verboseFlg {
		fmt.Println("inDict=", inDict)
	}

	if serverURIStrFlgChk == "NONE" {
		fmt.Println("NOTE: Skip save to Consul because -uri == NONE")
	}

	saveOK := true
	if serverURIStrFlgChk != "NONE" {
		// The delta is always computed against the live Consul state
		// (one recursive read per server). No local cache file is used:
		// manual edits in Consul are detected via the Flags fingerprint,
		// reported and restored.
		saveOK = saveValuesToConsuls(inDict, serverURIs, pargs)
	}

	if saveReadable != "NONE" {
		// save a human readable file to allow easier debugging
		jutil.SaveDictToFile(inDict, saveReadable, false, pargs)
	}
	if reqs, conns := jutil.HTTPStats(); reqs > 0 {
		fmt.Printf("HTTP: %d request(s) over %d connection(s)\n", reqs, conns)
	}
	jutil.Elap("file2Consul complete run", start, jutil.Nowms())
	if !saveOK {
		os.Exit(1)
	}
} //main
