import 'dart:async';
import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:http/http.dart' as http;
import 'package:seatd_client/seatd_client.dart';

const displayAppVersion = '0.1.0';

/// How often a paired display asks for a new snapshot.
const syncInterval = Duration(seconds: 30);

/// How long one API request may take before it counts as failed.
///
/// A sync makes two requests, so a hung sync ends before the next one is due.
const defaultRequestTimeout = Duration(seconds: 10);

/// Data older than this is never shown as live: three missed syncs in a row.
const staleAfter = Duration(seconds: 90);

const demoOrganisationId = '11111111-1111-1111-1111-111111111111';
const demoLocationId = '22222222-2222-2222-2222-222222222222';

void main() {
  const baseUrl = String.fromEnvironment('SEATD_API_BASE_URL');
  final gateway = baseUrl.isEmpty
      ? DemoDisplayGateway()
      : SeatdHttpDisplayGateway(baseUrl: Uri.parse(baseUrl));
  runApp(SeatdDisplayApp(gateway: gateway, store: const SecureDisplayStore()));
}

class SeatdDisplayApp extends StatelessWidget {
  const SeatdDisplayApp({
    super.key,
    required this.gateway,
    required this.store,
    this.now = DateTime.now,
  });

  final DisplayGateway gateway;
  final DisplayStore store;
  final DateTime Function() now;

  @override
  Widget build(BuildContext context) {
    return MaterialApp(
      title: 'Seatd Display',
      theme: ThemeData(
        colorScheme: ColorScheme.fromSeed(seedColor: const Color(0xff1f6f55)),
        scaffoldBackgroundColor: const Color(0xfff4f5f2),
      ),
      home: DisplayScreen(gateway: gateway, store: store, now: now),
    );
  }
}

class DisplayScreen extends StatefulWidget {
  const DisplayScreen({
    super.key,
    required this.gateway,
    required this.store,
    this.now = DateTime.now,
  });

  final DisplayGateway gateway;
  final DisplayStore store;
  final DateTime Function() now;

  @override
  State<DisplayScreen> createState() => _DisplayScreenState();
}

class _DisplayScreenState extends State<DisplayScreen> {
  final _codeController = TextEditingController();
  Timer? _timer;
  String? _credential;
  CachedSnapshot? _cached;
  bool _isOnline = false;
  bool _isPairing = false;
  bool _isSyncing = false;
  String? _message;

  @override
  void initState() {
    super.initState();
    unawaited(_restore());
  }

  @override
  void dispose() {
    _timer?.cancel();
    _codeController.dispose();
    super.dispose();
  }

  Future<void> _restore() async {
    final credential = await widget.store.readCredential();
    final cached = await widget.store.readSnapshot();
    if (!mounted) {
      return;
    }
    setState(() {
      _credential = credential;
      _cached = cached;
    });
    if (credential != null) {
      _startTimer();
      await _sync();
    }
  }

  void _startTimer() {
    _timer ??= Timer.periodic(syncInterval, (_) {
      // Rebuild even if a sync is still waiting, so ageing data turns stale.
      setState(() {});
      unawaited(_sync());
    });
  }

  Future<void> _pair() async {
    setState(() {
      _isPairing = true;
      _message = null;
    });
    try {
      final result = await widget.gateway.pair(_codeController.text);
      await widget.store.writeCredential(result.credential);
      setState(() {
        _credential = result.credential;
        _isOnline = true;
      });
      _startTimer();
      await _sync();
    } catch (_) {
      setState(() {
        _message = 'Pairing failed';
      });
    } finally {
      if (mounted) {
        setState(() {
          _isPairing = false;
        });
      }
    }
  }

  Future<void> _sync() async {
    final credential = _credential;
    if (credential == null || _isSyncing) {
      return;
    }
    setState(() {
      _isSyncing = true;
    });
    try {
      await widget.gateway.heartbeat(credential);
      final snapshot = await widget.gateway.loadSnapshot(credential);
      final cached = CachedSnapshot(
        snapshot: snapshot,
        receivedAt: widget.now(),
      );
      await widget.store.writeSnapshot(cached);
      setState(() {
        _cached = cached;
        _isOnline = true;
        _message = null;
      });
    } catch (_) {
      setState(() {
        _isOnline = false;
        _message = 'Offline: showing last known data';
      });
    } finally {
      if (mounted) {
        setState(() {
          _isSyncing = false;
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    if (_credential == null) {
      return PairingView(
        controller: _codeController,
        isPairing: _isPairing,
        message: _message,
        onPair: _pair,
      );
    }
    final now = widget.now();
    final receivedAt = _cached?.receivedAt;
    final freshness = !_isOnline
        ? DisplayFreshness.offline
        : _cached != null && isStale(receivedAt, now)
        ? DisplayFreshness.stale
        : DisplayFreshness.live;
    return LiveDisplayView(
      snapshot: _cached?.snapshot,
      freshness: freshness,
      isSyncing: _isSyncing,
      updatedLabel: _cached == null
          ? 'No sync yet'
          : updatedLabel(receivedAt, now),
      message: freshness == DisplayFreshness.stale
          ? 'Not updating: showing last known data'
          : _message,
      onRefresh: _sync,
    );
  }
}

enum DisplayFreshness {
  live('Live'),
  stale('Stale'),
  offline('Offline');

  const DisplayFreshness(this.label);

  final String label;
}

/// Whether data received at [receivedAt] is too old to be shown as live.
///
/// An unknown time counts as stale. So does one well in the future, which means
/// the device clock has moved and the real age can't be known.
bool isStale(DateTime? receivedAt, DateTime now) =>
    receivedAt == null || now.difference(receivedAt).abs() >= staleAfter;

/// Describes when data was received, with the date unless that was today.
String updatedLabel(DateTime? receivedAt, DateTime now) {
  if (receivedAt == null) {
    return 'Update time unknown';
  }
  final received = receivedAt.toLocal().toIso8601String();
  final date = received.substring(0, 10);
  final time = received.substring(11, 16);
  final today = now.toLocal().toIso8601String().substring(0, 10);
  return date == today ? 'Updated $time' : 'Updated $date $time';
}

class PairingView extends StatelessWidget {
  const PairingView({
    super.key,
    required this.controller,
    required this.isPairing,
    required this.message,
    required this.onPair,
  });

  final TextEditingController controller;
  final bool isPairing;
  final String? message;
  final VoidCallback onPair;

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 460),
          child: Padding(
            padding: const EdgeInsets.all(24),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                Text(
                  'Seatd Display',
                  style: Theme.of(context).textTheme.headlineMedium,
                ),
                const SizedBox(height: 24),
                TextField(
                  controller: controller,
                  autofocus: true,
                  decoration: const InputDecoration(labelText: 'Pairing code'),
                  textCapitalization: TextCapitalization.characters,
                ),
                const SizedBox(height: 14),
                FilledButton(
                  onPressed: isPairing ? null : onPair,
                  child: Text(isPairing ? 'Pairing' : 'Pair display'),
                ),
                if (message != null) ...[
                  const SizedBox(height: 12),
                  Text(
                    message!,
                    style: TextStyle(
                      color: Theme.of(context).colorScheme.error,
                    ),
                  ),
                ],
              ],
            ),
          ),
        ),
      ),
    );
  }
}

class LiveDisplayView extends StatelessWidget {
  const LiveDisplayView({
    super.key,
    required this.snapshot,
    required this.freshness,
    required this.isSyncing,
    required this.updatedLabel,
    required this.message,
    required this.onRefresh,
  });

  final LocationSnapshotResponse? snapshot;
  final DisplayFreshness freshness;
  final bool isSyncing;
  final String updatedLabel;
  final String? message;
  final VoidCallback onRefresh;

  @override
  Widget build(BuildContext context) {
    final tables = snapshot?.tables ?? const <TableState>[];
    final occupied = tables
        .where((table) => table.occupancy.status == 'occupied')
        .length;
    final available = tables.length - occupied;
    return Scaffold(
      body: SafeArea(
        child: LayoutBuilder(
          builder: (context, _) {
            return Padding(
              padding: const EdgeInsets.all(20),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  DisplayHeader(
                    freshness: freshness,
                    isSyncing: isSyncing,
                    updatedLabel: updatedLabel,
                    onRefresh: onRefresh,
                  ),
                  if (message != null) OfflineBanner(message: message!),
                  const SizedBox(height: 18),
                  AvailabilitySummary(available: available, occupied: occupied),
                  const SizedBox(height: 18),
                  Expanded(child: FloorPlan(tables: tables)),
                ],
              ),
            );
          },
        ),
      ),
    );
  }
}

class DisplayHeader extends StatelessWidget {
  const DisplayHeader({
    super.key,
    required this.freshness,
    required this.isSyncing,
    required this.updatedLabel,
    required this.onRefresh,
  });

  final DisplayFreshness freshness;
  final bool isSyncing;
  final String updatedLabel;
  final VoidCallback onRefresh;

  @override
  Widget build(BuildContext context) {
    return Row(
      children: [
        Expanded(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(
                'Seatd Display',
                style: Theme.of(context).textTheme.headlineSmall,
              ),
              Text(
                freshness.label,
                style: TextStyle(
                  color: freshness == DisplayFreshness.live
                      ? const Color(0xff1f6f55)
                      : const Color(0xff8f4a12),
                ),
              ),
            ],
          ),
        ),
        Text(updatedLabel),
        const SizedBox(width: 12),
        IconButton(
          onPressed: isSyncing ? null : onRefresh,
          icon: const Icon(Icons.refresh),
        ),
      ],
    );
  }
}

class OfflineBanner extends StatelessWidget {
  const OfflineBanner({super.key, required this.message});

  final String message;

  @override
  Widget build(BuildContext context) {
    return Container(
      margin: const EdgeInsets.only(top: 12),
      padding: const EdgeInsets.all(12),
      decoration: BoxDecoration(
        color: const Color(0xfffff8d8),
        border: Border.all(color: const Color(0xffd7b640)),
        borderRadius: BorderRadius.circular(8),
      ),
      child: Text(message),
    );
  }
}

class AvailabilitySummary extends StatelessWidget {
  const AvailabilitySummary({
    super.key,
    required this.available,
    required this.occupied,
  });

  final int available;
  final int occupied;

  @override
  Widget build(BuildContext context) {
    return Row(
      children: [
        Expanded(
          child: SummaryTile(
            label: 'Available',
            value: available,
            color: const Color(0xff1f6f55),
          ),
        ),
        const SizedBox(width: 12),
        Expanded(
          child: SummaryTile(
            label: 'Occupied',
            value: occupied,
            color: const Color(0xffbf5b38),
          ),
        ),
      ],
    );
  }
}

class SummaryTile extends StatelessWidget {
  const SummaryTile({
    super.key,
    required this.label,
    required this.value,
    required this.color,
  });

  final String label;
  final int value;
  final Color color;

  @override
  Widget build(BuildContext context) {
    return Container(
      padding: const EdgeInsets.all(18),
      decoration: BoxDecoration(
        color: Colors.white,
        border: Border.all(color: const Color(0xffd9ded6)),
        borderRadius: BorderRadius.circular(8),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(label, style: Theme.of(context).textTheme.titleMedium),
          Text(
            '$value',
            style: Theme.of(
              context,
            ).textTheme.displaySmall?.copyWith(color: color),
          ),
        ],
      ),
    );
  }
}

class FloorPlan extends StatelessWidget {
  const FloorPlan({super.key, required this.tables});

  final List<TableState> tables;

  @override
  Widget build(BuildContext context) {
    if (tables.isEmpty) {
      return const Center(child: Text('No tables available'));
    }
    return Container(
      decoration: BoxDecoration(
        color: Colors.white,
        border: Border.all(color: const Color(0xffd9ded6)),
        borderRadius: BorderRadius.circular(8),
      ),
      child: GridView.builder(
        padding: const EdgeInsets.all(14),
        gridDelegate: const SliverGridDelegateWithMaxCrossAxisExtent(
          maxCrossAxisExtent: 180,
          mainAxisSpacing: 12,
          crossAxisSpacing: 12,
          childAspectRatio: 1.35,
        ),
        itemCount: tables.length,
        itemBuilder: (context, index) => DisplayTableTile(state: tables[index]),
      ),
    );
  }
}

class DisplayTableTile extends StatelessWidget {
  const DisplayTableTile({super.key, required this.state});

  final TableState state;

  @override
  Widget build(BuildContext context) {
    final occupied = state.occupancy.status == 'occupied';
    return Container(
      padding: const EdgeInsets.all(12),
      decoration: BoxDecoration(
        color: occupied ? const Color(0xfffff2ec) : const Color(0xfff5fff8),
        border: Border.all(
          color: occupied ? const Color(0xffbf5b38) : const Color(0xff287b5f),
          width: 2,
        ),
        borderRadius: BorderRadius.circular(
          state.table.shape == 'circle' ? 90 : 8,
        ),
      ),
      child: Column(
        mainAxisAlignment: MainAxisAlignment.center,
        children: [
          Text(
            state.table.label,
            style: Theme.of(context).textTheme.headlineSmall,
          ),
          Text('Seats ${state.table.capacityLabel}'),
          Text(occupied ? 'Occupied' : 'Available'),
        ],
      ),
    );
  }
}

abstract class DisplayGateway {
  Future<PairDeviceResponse> pair(String code);
  Future<Device> heartbeat(String credential);
  Future<LocationSnapshotResponse> loadSnapshot(String credential);
}

class SeatdHttpDisplayGateway implements DisplayGateway {
  SeatdHttpDisplayGateway({
    required this.baseUrl,
    http.Client? client,
    this.requestTimeout = defaultRequestTimeout,
  }) : _client = client ?? http.Client();

  final Uri baseUrl;
  final Duration requestTimeout;
  final http.Client _client;

  @override
  Future<PairDeviceResponse> pair(String code) async {
    final response = await _send(
      'POST',
      pairDeviceEndpoint,
      headers: const {'Content-Type': 'application/json'},
      body: jsonEncode(
        PairDeviceRequest(
          code: code,
          platform: 'android',
          appVersion: displayAppVersion,
          name: 'Dining room display',
          capabilities: const {'rotation': true, 'offlineCache': true},
        ).toJson(),
      ),
    );
    return PairDeviceResponse.fromJson(_decodeSuccess(response));
  }

  @override
  Future<Device> heartbeat(String credential) async {
    final response = await _send(
      'POST',
      deviceHeartbeatEndpoint,
      headers: {
        'Authorization': 'Bearer $credential',
        'Content-Type': 'application/json',
      },
      body: jsonEncode(
        const DeviceHeartbeatRequest(
          appVersion: displayAppVersion,
          capabilities: {'rotation': true, 'offlineCache': true},
        ).toJson(),
      ),
    );
    return Device.fromJson(_decodeSuccess(response));
  }

  @override
  Future<LocationSnapshotResponse> loadSnapshot(String credential) async {
    final response = await _send(
      'GET',
      displaySnapshotEndpoint,
      headers: {'Authorization': 'Bearer $credential'},
    );
    return LocationSnapshotResponse.fromJson(_decodeSuccess(response));
  }

  /// Sends a request, closing its connection if it exceeds [requestTimeout].
  Future<http.Response> _send(
    String method,
    String endpoint, {
    required Map<String, String> headers,
    String? body,
  }) async {
    final abort = Completer<void>();
    final request = http.AbortableRequest(
      method,
      baseUrl.resolve(endpoint),
      abortTrigger: abort.future,
    )..headers.addAll(headers);
    if (body != null) {
      request.body = body;
    }
    try {
      return await _client
          .send(request)
          .then(http.Response.fromStream)
          .timeout(requestTimeout);
    } on TimeoutException {
      abort.complete();
      rethrow;
    }
  }

  Map<String, Object?> _decodeSuccess(http.Response response) {
    final body = jsonDecode(response.body) as Map<String, Object?>;
    if (response.statusCode >= 200 && response.statusCode < 300) {
      return body;
    }
    throw StateError(SeatdErrorResponse.fromJson(body).error.message);
  }
}

class DemoDisplayGateway implements DisplayGateway {
  @override
  Future<PairDeviceResponse> pair(String code) async => PairDeviceResponse(
    credential: 'demo-credential',
    device: Device(
      id: '66666666-6666-6666-6666-666666666666',
      organisationId: demoOrganisationId,
      locationId: demoLocationId,
      name: 'Demo display',
      deviceType: 'display',
      platform: 'android',
      appVersion: displayAppVersion,
      trustState: 'trusted',
      registeredAt: DateTime.now().toUtc().toIso8601String(),
      heartbeatIntervalSeconds: 60,
    ),
  );

  @override
  Future<Device> heartbeat(String credential) async => Device(
    id: '66666666-6666-6666-6666-666666666666',
    organisationId: demoOrganisationId,
    locationId: demoLocationId,
    name: 'Demo display',
    deviceType: 'display',
    platform: 'android',
    appVersion: displayAppVersion,
    trustState: 'trusted',
    registeredAt: DateTime.now().toUtc().toIso8601String(),
    lastHeartbeatAt: DateTime.now().toUtc().toIso8601String(),
    heartbeatIntervalSeconds: 60,
  );

  @override
  Future<LocationSnapshotResponse> loadSnapshot(String credential) async {
    final now = DateTime.now().toUtc().toIso8601String();
    return LocationSnapshotResponse(
      organisationId: demoOrganisationId,
      locationId: demoLocationId,
      cursor: 'display-demo',
      tables: [
        _table(
          '55555555-5555-5555-5555-555555555551',
          'T1',
          '4',
          'available',
          now,
        ),
        _table(
          '55555555-5555-5555-5555-555555555552',
          'T2',
          '2',
          'occupied',
          now,
        ),
        _table(
          '55555555-5555-5555-5555-555555555553',
          'T3',
          '6',
          'available',
          now,
        ),
        _table(
          '55555555-5555-5555-5555-555555555554',
          'Bar 1',
          '2',
          'occupied',
          now,
        ),
      ],
      assists: const [],
    );
  }

  TableState _table(
    String id,
    String label,
    String capacity,
    String status,
    String updatedAt,
  ) => TableState(
    table: SeatdTable(
      id: id,
      floorId: '33333333-3333-3333-3333-333333333333',
      zoneId: '44444444-4444-4444-4444-444444444441',
      label: label,
      capacityLabel: capacity,
      shape: 'rectangle',
      geometry: const {},
      version: 1,
    ),
    occupancy: Occupancy(status: status, version: 1, updatedAt: updatedAt),
  );
}

/// A snapshot together with when this display received it from the API.
class CachedSnapshot {
  const CachedSnapshot({required this.snapshot, required this.receivedAt});

  final LocationSnapshotResponse snapshot;

  /// Null when the data was saved by a version that did not record the time.
  final DateTime? receivedAt;
}

abstract class DisplayStore {
  Future<String?> readCredential();
  Future<void> writeCredential(String credential);
  Future<CachedSnapshot?> readSnapshot();
  Future<void> writeSnapshot(CachedSnapshot cached);
}

class SecureDisplayStore implements DisplayStore {
  const SecureDisplayStore();

  static const _storage = FlutterSecureStorage();
  static const _credentialKey = 'seatd.display.credential';
  static const _snapshotKey = 'seatd.display.snapshot';

  @override
  Future<String?> readCredential() => _storage.read(key: _credentialKey);

  @override
  Future<void> writeCredential(String credential) =>
      _storage.write(key: _credentialKey, value: credential);

  @override
  Future<CachedSnapshot?> readSnapshot() async {
    final encoded = await _storage.read(key: _snapshotKey);
    if (encoded == null) {
      return null;
    }
    final json = jsonDecode(encoded) as Map<String, Object?>;
    return CachedSnapshot(
      snapshot: LocationSnapshotResponse.fromJson(json),
      receivedAt: DateTime.tryParse(json['receivedAt'] as String? ?? ''),
    );
  }

  @override
  Future<void> writeSnapshot(CachedSnapshot cached) {
    final snapshot = cached.snapshot;
    return _storage.write(
      key: _snapshotKey,
      value: jsonEncode({
        'organisationId': snapshot.organisationId,
        'locationId': snapshot.locationId,
        'cursor': snapshot.cursor,
        'tables': snapshot.tables.map(_tableStateJson).toList(),
        'assists': snapshot.assists.map(_assistJson).toList(),
        'receivedAt': cached.receivedAt?.toUtc().toIso8601String(),
      }),
    );
  }
}

Map<String, Object?> _tableStateJson(TableState state) => {
  'table': {
    'id': state.table.id,
    'floorId': state.table.floorId,
    'zoneId': state.table.zoneId,
    'label': state.table.label,
    'capacityLabel': state.table.capacityLabel,
    'shape': state.table.shape,
    'geometry': state.table.geometry,
    'version': state.table.version,
  },
  'occupancy': {
    'status': state.occupancy.status,
    if (state.occupancy.currentSessionId != null)
      'currentSessionId': state.occupancy.currentSessionId,
    'version': state.occupancy.version,
    'updatedAt': state.occupancy.updatedAt,
  },
};

Map<String, Object?> _assistJson(Assist assist) => {
  'id': assist.id,
  'tableId': assist.tableId,
  if (assist.tableSessionId != null) 'tableSessionId': assist.tableSessionId,
  'status': assist.status,
  'requestedAt': assist.requestedAt,
  'version': assist.version,
  if (assist.note != null) 'note': assist.note,
};
