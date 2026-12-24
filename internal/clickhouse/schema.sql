-- NetFlow / IPFIX / sFlow: goflow2 -> Kafka topic "flows" (JSON) ->
-- flows_queue (Kafka engine) -> flows_mv -> flows. Run by
-- "akvarelo -create-tables"; every statement can run again.
-- {{…}} is filled in by tables.go.

-- Names and sampling rates of exporters that do not send them: the
-- exporter list of Akvarelo's settings.
CREATE TABLE IF NOT EXISTS exporter_list (addr String, name String, sampling UInt64)
ENGINE = MergeTree ORDER BY addr;

CREATE OR REPLACE DICTIONARY exporters (
  addr String,
  name String,
  sampling UInt64
)
PRIMARY KEY addr
SOURCE({{source exporter_list}})
LAYOUT(COMPLEX_KEY_HASHED())
LIFETIME(MIN 30 MAX 60);

-- AS of public addresses and AS names, loaded weekly by Akvarelo. Prefixes
-- are IPv6, IPv4 ones mapped (::ffff:a.b.c.d/1xx).
CREATE TABLE IF NOT EXISTS asn_prefix_list (prefix String, asn UInt32)
ENGINE = MergeTree ORDER BY prefix;

CREATE TABLE IF NOT EXISTS asn_list (asn UInt64, name String)
ENGINE = MergeTree ORDER BY asn;

CREATE OR REPLACE DICTIONARY asn_prefixes (
  prefix String,
  asn UInt32
)
PRIMARY KEY prefix
SOURCE({{source asn_prefix_list}})
LAYOUT(IP_TRIE())
LIFETIME(MIN 300 MAX 600);

-- Same name and columns as Akvorado's, so Akvarelo reads either.
CREATE OR REPLACE DICTIONARY asns (
  asn UInt64,
  name String
)
PRIMARY KEY asn
SOURCE({{source asn_list}})
LAYOUT(HASHED())
LIFETIME(MIN 300 MAX 600);

-- Column names as in Akvorado's table, so Akvarelo and Akvokluzo read
-- either. The network attributes are ALIAS columns: Akvarelo applies its
-- network list at query time.
CREATE TABLE IF NOT EXISTS flows (
  TimeReceived DateTime CODEC(DoubleDelta, LZ4),
  ExporterAddress IPv6,
  ExporterName LowCardinality(String),
  SamplingRate UInt64,
  SrcAddr IPv6,
  DstAddr IPv6,
  SrcAS UInt32,
  DstAS UInt32,
  Proto UInt8,
  SrcPort UInt16,
  DstPort UInt16,
  Bytes UInt64,
  Packets UInt64,
  SrcNetName String ALIAS '',
  DstNetName String ALIAS '',
  SrcNetRole String ALIAS '',
  DstNetRole String ALIAS '',
  SrcNetSite String ALIAS '',
  DstNetSite String ALIAS ''
)
ENGINE = MergeTree
PARTITION BY toYYYYMMDD(TimeReceived)
ORDER BY (TimeReceived, ExporterAddress)
TTL TimeReceived + INTERVAL 30 DAY DELETE;

-- Queue and view are replaced on every run so changes apply; the consumer
-- group keeps its offsets in Kafka, so nothing is lost meanwhile.
DROP VIEW IF EXISTS flows_mv;
DROP TABLE IF EXISTS flows_queue;

CREATE TABLE flows_queue (
  time_received_ns UInt64,
  sampler_address String,
  sampling_rate UInt64,
  src_addr String,
  dst_addr String,
  src_as UInt32,
  dst_as UInt32,
  proto String,
  src_port UInt16,
  dst_port UInt16,
  bytes UInt64,
  packets UInt64
)
ENGINE = Kafka
SETTINGS
  kafka_broker_list = {{kafka}},
  kafka_topic_list = 'flows',
  kafka_group_name = 'clickhouse',
  kafka_format = 'JSONEachRow',
  kafka_skip_broken_messages = 1000,
  kafka_flush_interval_ms = 5000,
  input_format_skip_unknown_fields = 1,
  input_format_json_read_numbers_as_strings = 1;

CREATE MATERIALIZED VIEW flows_mv TO flows AS
SELECT
  toDateTime(intDiv(time_received_ns, 1000000000)) AS TimeReceived,
  toIPv6(sampler_address) AS ExporterAddress,
  dictGetOrDefault('exporters', 'name', tuple(sampler_address), sampler_address) AS ExporterName,
  if(sampling_rate > 0, sampling_rate,
     dictGetOrDefault('exporters', 'sampling', tuple(sampler_address), toUInt64(1))) AS SamplingRate,
  toIPv6(src_addr) AS SrcAddr,
  toIPv6(dst_addr) AS DstAddr,
  -- the exporter's AS if it sends one, else the table's
  if(src_as > 0, src_as, dictGetOrDefault('asn_prefixes', 'asn', tuple(toIPv6(src_addr)), toUInt32(0))) AS SrcAS,
  if(dst_as > 0, dst_as, dictGetOrDefault('asn_prefixes', 'asn', tuple(toIPv6(dst_addr)), toUInt32(0))) AS DstAS,
  -- goflow2 is told to write the number; names are mapped in case it does not
  if(isNull(toUInt8OrNull(proto)),
     transform(upper(proto), ['ICMP', 'IGMP', 'TCP', 'UDP', 'GRE', 'ESP', 'AH', 'IPV6-ICMP', 'ICMPV6', 'OSPF', 'SCTP'],
               [1, 2, 6, 17, 47, 50, 51, 58, 58, 89, 132], 0),
     toUInt8(proto)) AS Proto,
  src_port AS SrcPort,
  dst_port AS DstPort,
  bytes AS Bytes,
  packets AS Packets
FROM flows_queue
WHERE src_addr != '' AND dst_addr != '';

-- Hourly sums for long windows: a week of raw flows is hundreds of millions
-- of rows, the sums a few million. Bytes and packets are multiplied by the
-- sampling rate already (SamplingRate is 1 here). A random client port
-- (>= 32768, facing a port from 1 to 32767) becomes 65535: the server port,
-- the addresses and the sums stay exact, only the client port number goes.
-- Port 0 means the exporter did not know the port, so the other one stays.
-- The view feeds it from every insert into flows; dropping it would lose the
-- rows in between, so tables.go changes its query in place.
CREATE TABLE IF NOT EXISTS flows_1h (
  TimeReceived DateTime CODEC(DoubleDelta, LZ4),
  ExporterName LowCardinality(String),
  SrcAddr IPv6,
  DstAddr IPv6,
  SrcAS UInt32,
  DstAS UInt32,
  Proto UInt8,
  SrcPort UInt16,
  DstPort UInt16,
  Bytes UInt64,
  Packets UInt64,
  Flows UInt64,
  SamplingRate UInt64 ALIAS 1,
  SrcNetName String ALIAS '',
  DstNetName String ALIAS '',
  SrcNetRole String ALIAS '',
  DstNetRole String ALIAS '',
  SrcNetSite String ALIAS '',
  DstNetSite String ALIAS ''
)
ENGINE = SummingMergeTree((Bytes, Packets, Flows))
PARTITION BY toYYYYMM(TimeReceived)
ORDER BY (TimeReceived, SrcAddr, DstAddr, Proto, DstPort, SrcPort, ExporterName, SrcAS, DstAS)
TTL TimeReceived + INTERVAL 90 DAY DELETE;

CREATE MATERIALIZED VIEW IF NOT EXISTS flows_1h_mv TO flows_1h AS
SELECT
  toStartOfHour(TimeReceived) AS TimeReceived,
  ExporterName, SrcAddr, DstAddr, SrcAS, DstAS, Proto,
  if(SrcPort >= 32768 AND DstPort BETWEEN 1 AND 32767, 65535, SrcPort) AS SrcPort,
  if(DstPort >= 32768 AND SrcPort BETWEEN 1 AND 32767, 65535, DstPort) AS DstPort,
  sum(Bytes * SamplingRate) AS Bytes,
  sum(Packets * SamplingRate) AS Packets,
  count() AS Flows
FROM flows
GROUP BY ALL;
