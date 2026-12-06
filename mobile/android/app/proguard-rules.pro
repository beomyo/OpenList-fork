# Room generates <Database>_Impl classes that are instantiated reflectively by
# name, and WorkManager's DatabaseImplFactory looks up their no-argument
# constructor. R8 strips constructors it considers unused, which made the app
# crash in androidx.startup.InitializationProvider with
# NoSuchMethodException: androidx.work.impl.WorkDatabase_Impl.<init> [].
-keep class * extends androidx.room.RoomDatabase { <init>(); }
-keep class androidx.work.impl.WorkDatabase_Impl { *; }
-keep class * extends androidx.work.impl.WorkDatabase_Impl { *; }

# Room's generated code is resolved by reflection.
-keep class * extends androidx.room.RoomDatabase
-keep @androidx.room.Entity class *
-dontwarn androidx.room.paging.**

# WorkManager discovers Worker subclasses and initializers by name.
-keep class * extends androidx.work.ListenableWorker { <init>(...); }
-keep class * extends androidx.work.Worker { *; }
-keep class * extends androidx.work.CoroutineWorker { *; }
-keep class * implements androidx.work.WorkerFactory { *; }
-keep class androidx.startup.** { *; }

# WorkManager's own initializers are listed in its manifest/annotation index.
-keep class androidx.work.WorkManagerInitializer { *; }
-keep class androidx.work.impl.background.systemjob.SystemJobService { *; }
-keep class androidx.work.impl.foreground.SystemForegroundService { *; }
