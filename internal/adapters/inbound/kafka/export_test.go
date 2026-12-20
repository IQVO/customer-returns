package kafka

import kafkago "github.com/segmentio/kafka-go"

// ReaderConfigOf is the kafka-go configuration the consumer's reader is built
// with in Run, once the topic wait has passed (ADR 0014), for the external
// contract tests.
func ReaderConfigOf(c *Consumer) kafkago.ReaderConfig {
	return readerConfig(c.reader.brokers, c.reader.topic, c.reader.groupID)
}
