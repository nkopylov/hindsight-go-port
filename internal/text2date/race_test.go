//go:build race

package text2date

// corpusStride: under the race detector TestCorpus checks every 16th row, as the full corpus outlasts CI's timeout.
const corpusStride = 16
