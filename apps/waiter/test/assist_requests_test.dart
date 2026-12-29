import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:seatd_client/seatd_client.dart';
import 'package:seatd_waiter/data/assist_alerter.dart';
import 'package:seatd_waiter/data/local_waiter_store.dart';
import 'package:seatd_waiter/data/waiter_gateway.dart';
import 'package:seatd_waiter/data/waiter_session_store.dart';
import 'package:seatd_waiter/domain/waiter_models.dart';
import 'package:seatd_waiter/main.dart';

const _t1 = '55555555-5555-5555-5555-555555555551';
const _rooftopTable = '55555555-5555-5555-5555-555555555554';

void main() {
  group('request label', () {
    test('names the action the guest chose', () {
      expect(assistRequestLabel(_assist(actionKey: 'request_bill')), 'Bill');
      expect(assistRequestLabel(_assist(actionKey: 'request_water')), 'Water');
      expect(
        assistRequestLabel(_assist(actionKey: 'call_waiter')),
        'Call waiter',
      );
    });

    test('reads a venue-defined action', () {
      expect(
        assistRequestLabel(_assist(actionKey: 'request_high_chair')),
        'High chair',
      );
    });

    test('includes a note', () {
      expect(assistRequestLabel(_assist(note: 'Allergy')), 'Allergy');
      expect(
        assistRequestLabel(_assist(actionKey: 'request_bill', note: 'Card')),
        'Bill: Card',
      );
    });

    test('falls back when the request says nothing', () {
      expect(assistRequestLabel(_assist()), 'Needs help');
    });
  });

  group('request details survive', () {
    test('an acknowledgement from another device', () {
      final store = LocalWaiterStore();
      store.applyRealtimeMessage(_requested('a1', 'request_bill'));
      store.applyRealtimeMessage(_changed('a1', 'acknowledged', 2));

      final assist = store.state.assists.single;
      expect(assist.status, 'acknowledged');
      expect(assist.actionKey, 'request_bill');
      expect(assist.requestedAt, '2026-08-30T10:00:00Z');
    });

    test('an acknowledgement on this device', () {
      final store = LocalWaiterStore();
      store.applyRealtimeMessage(_requested('a1', 'request_bill'));
      store.changeAssist(
        store.state.assists.single,
        CommandType.acknowledgeAssist,
      );

      expect(store.state.assists.single.actionKey, 'request_bill');
    });

    test('the cached snapshot', () async {
      FlutterSecureStorage.setMockInitialValues({});
      const sessions = SecureWaiterSessionStore();
      await sessions.writeSnapshot(
        LocationSnapshotResponse(
          organisationId: demoOrganisationId,
          locationId: demoLocationId,
          cursor: 'c',
          tables: const [],
          assists: [_assist(actionKey: 'request_bill')],
        ),
      );

      final restored = await sessions.readSnapshot();
      expect(restored!.assists.single.actionKey, 'request_bill');
    });
  });

  group('alerts', () {
    testWidgets('stay quiet for requests already open at launch', (
      tester,
    ) async {
      final app = await _launch(tester);

      expect(app.alerter.alerts, 0);
    });

    testWidgets('sound once for a new request and name the table', (
      tester,
    ) async {
      final app = await _launch(tester);

      app.gateway.realtime.add(_requested('a1', 'request_bill'));
      await tester.pump();
      await tester.pump();

      expect(app.alerter.alerts, 1);
      expect(find.text('T1: Bill'), findsOneWidget);

      app.gateway.realtime.add(_changed('a1', 'acknowledged', 2));
      await tester.pump();
      await tester.pump();

      expect(app.alerter.alerts, 1);
    });

    testWidgets('name a table on a floor that is not on screen', (
      tester,
    ) async {
      final app = await _launch(tester);

      app.gateway.realtime.add(
        _requested('a1', 'request_water', tableId: _rooftopTable),
      );
      await tester.pump();
      await tester.pump();

      expect(find.text('R1: Water'), findsOneWidget);
    });

    testWidgets('sound once for requests missed while disconnected', (
      tester,
    ) async {
      final app = await _launch(tester);

      app.gateway.missedEvents = [
        _requested('a1', 'request_bill'),
        _requested('a2', 'request_water', tableId: _rooftopTable),
        _requested('done', 'call_waiter'),
        _changed('done', 'resolved', 2),
      ];
      app.gateway.dropConnection();
      await tester.pump();
      await tester.pump(const Duration(seconds: 3));
      await tester.pump();
      await tester.pump();

      expect(app.alerter.alerts, 1);
      expect(find.text('T1: Bill\nR1: Water'), findsOneWidget);
    });

    testWidgets('that fail do not break the floor', (tester) async {
      final app = await _launch(tester);
      app.alerter.error = StateError('no audio device');

      app.gateway.realtime.add(_requested('a1', 'request_bill'));
      await tester.pump();
      await tester.pump();

      expect(find.text('T1: Bill'), findsOneWidget);
    });
  });

  testWidgets('a phone shows what each table asked for', (tester) async {
    final app = await _launch(tester, size: const Size(390, 844));
    expect(find.text('Water'), findsOneWidget);

    app.gateway.realtime.add(_requested('a1', 'request_bill'));
    app.gateway.realtime.add(_requested('a2', 'call_waiter'));
    await tester.pump();
    await tester.pump();

    expect(find.text('Bill +1 more'), findsOneWidget);
  });

  testWidgets('a table with a request and a queued change fits its card', (
    tester,
  ) async {
    final app = await _launch(tester);
    app.gateway.holdCommands = true;

    await tester.tap(find.text('T2').last);
    await tester.pump();
    await tester.pump();

    // An overflowing card would fail the test by itself.
    expect(find.text('Queued'), findsOneWidget);
    expect(find.byTooltip('Acknowledge assist'), findsOneWidget);
  });

  testWidgets('the request list shows the request, not its status', (
    tester,
  ) async {
    final app = await _launch(tester, size: const Size(1000, 800));
    app.gateway.realtime.add(_requested('a1', 'request_bill'));
    app.gateway.realtime.add(_changed('a1', 'acknowledged', 2));
    await tester.pump();
    await tester.pump();

    expect(find.text('pending'), findsNothing);
    expect(find.text('Bill (acknowledged)'), findsOneWidget);
  });
}

Assist _assist({String? actionKey, String? note}) => Assist(
  id: 'assist',
  tableId: _t1,
  status: 'pending',
  requestedAt: '2026-08-30T10:00:00Z',
  version: 1,
  actionKey: actionKey,
  note: note,
);

/// Matches the event the API writes for a guest QR request.
RealtimeMessage _requested(
  String id,
  String actionKey, {
  String tableId = _t1,
}) => _message(id, 'assist.requested', 1, '2026-08-30T10:00:00Z', {
  'assistId': id,
  'tableId': tableId,
  'status': 'pending',
  'source': 'guest_qr',
  'actionKey': actionKey,
});

/// Matches the event for a status change, which does not repeat the action.
RealtimeMessage _changed(String id, String status, int version) => _message(
  id,
  'assist.$status',
  version,
  '2026-08-30T10:05:00Z',
  {'assistId': id, 'tableId': _t1, 'status': status},
);

RealtimeMessage _message(
  String id,
  String type,
  int version,
  String occurredAt,
  Map<String, Object?> data,
) => RealtimeMessage(
  type: type,
  eventId: '$id-$version',
  organisationId: demoOrganisationId,
  locationId: demoLocationId,
  entityType: 'assist',
  entityId: id,
  version: version,
  occurredAt: occurredAt,
  data: data,
);

Future<({_LiveGateway gateway, _RecordingAlerter alerter})> _launch(
  WidgetTester tester, {
  Size size = const Size(800, 600),
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  final gateway = _LiveGateway();
  final alerter = _RecordingAlerter();
  await tester.pumpWidget(
    SeatdWaiterApp(
      gateway: gateway,
      sessionStore: MemoryWaiterSessionStore(session: demoWaiterSession),
      alerter: alerter,
    ),
  );
  await tester.pumpAndSettle();
  return (gateway: gateway, alerter: alerter);
}

/// The demo venue with a live connection the test can drive.
class _LiveGateway extends DemoWaiterGateway {
  var realtime = StreamController<RealtimeMessage>();
  List<RealtimeMessage> missedEvents = const [];
  bool holdCommands = false;

  void dropConnection() {
    final dropped = realtime;
    realtime = StreamController<RealtimeMessage>();
    unawaited(dropped.close());
  }

  @override
  Future<Object?> submitCommand(WaiterCommand command) =>
      holdCommands ? Completer<Object?>().future : super.submitCommand(command);

  @override
  Stream<RealtimeMessage> realtimeMessages(WaiterSession session) =>
      realtime.stream;

  @override
  Future<SyncEventsResponse> listEvents(
    WaiterSession session,
    String cursor,
  ) async => SyncEventsResponse(events: missedEvents, cursor: 'cursor-2');
}

class _RecordingAlerter implements AssistAlerter {
  int alerts = 0;
  Object? error;

  @override
  Future<void> alert() async {
    alerts++;
    if (error case final error?) {
      throw error;
    }
  }
}
